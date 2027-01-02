package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"go.kenn.io/msgvault/internal/notedates"
)

// PersonReminder includes the current display name and the date after any snooze.
type PersonReminder struct {
	ID            int64      `json:"id"`
	PersonID      int64      `json:"person_id"`
	PersonName    string     `json:"person_name"`
	Title         string     `json:"title"`
	DueDate       string     `json:"due_date"`
	SnoozedUntil  *string    `json:"snoozed_until,omitzero" nullable:"false"`
	EffectiveDate string     `json:"effective_date"`
	CompletedAt   *time.Time `json:"completed_at,omitzero" nullable:"false"`
	SourceEntryID *int64     `json:"source_entry_id,omitzero" nullable:"false"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

type PersonReminderInput struct {
	DryRun         bool
	PersonID       int64
	Title, DueDate string
	SourceEntryID  *int64
	SourceEntry    *DailyNoteEntryInput
}

type PersonReminderFilter struct {
	PersonID         int64  // 0 means every person
	DueOnOrBefore    string // "" means no bound; compares EffectiveDate
	IncludeCompleted bool
	Limit, Offset    int // Limit 0 means 100; capped at 500
}

type PersonReminderUpdate struct {
	Title           *string
	DueDate         *string
	SetSnoozedUntil bool    // true when the request named snoozed_until
	SnoozedUntil    *string // nil with SetSnoozedUntil clears the snooze
}

var (
	ErrInvalidPersonReminder  = errors.New("invalid person reminder")
	ErrPersonReminderNotFound = errors.New("person reminder not found")
)

const reminderSelect = `SELECT r.id, r.person_id, COALESCE(p.display_name, ''), r.title,
 r.due_date, r.snoozed_until, r.completed_at, r.source_entry_id, r.created_at, r.updated_at
 FROM person_reminders r JOIN persons p ON p.id = r.person_id`

func scanReminder(row scanner) (*PersonReminder, error) {
	var r PersonReminder
	err := row.Scan(&r.ID, &r.PersonID, &r.PersonName, &r.Title, &r.DueDate, &r.SnoozedUntil,
		&r.CompletedAt, &r.SourceEntryID, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPersonReminderNotFound
	}
	if err != nil {
		return nil, err
	}
	r.EffectiveDate = r.DueDate
	if r.SnoozedUntil != nil {
		r.EffectiveDate = *r.SnoozedUntil
	}
	return &r, nil
}

func validReminderTitle(title string) bool {
	return title != "" && utf8.RuneCountInString(title) <= notedates.MaxReminderTitleRunes
}

func (s *Store) CreatePersonReminderContext(ctx context.Context, input PersonReminderInput) (*PersonReminder, error) {
	title := strings.TrimSpace(input.Title)
	if !validReminderTitle(title) || !IsValidLocalDate(input.DueDate) ||
		input.SourceEntry != nil && (input.DryRun || input.SourceEntryID != nil) {
		return nil, ErrInvalidPersonReminder
	}
	var result *PersonReminder
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		var err error
		result, err = s.createPersonReminderTx(ctx, tx, input, title)
		return err
	})
	return result, err
}

func (s *Store) createPersonReminderTx(ctx context.Context, tx *loggedTx, input PersonReminderInput, title string) (*PersonReminder, error) {
	sourceID := input.SourceEntryID
	if input.SourceEntry != nil {
		note := *input.SourceEntry
		note.PersonIDs = []int64{input.PersonID}
		entry, err := s.createDailyNoteEntryTx(ctx, tx, note)
		if err != nil {
			return nil, err
		}
		sourceID = &entry.ID
	}
	var name string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(display_name, '') FROM persons WHERE id = ?`+s.dialect.SelectForUpdate(), input.PersonID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPersonNotFound
	}
	if err != nil {
		return nil, err
	}
	if input.SourceEntryID != nil {
		// Keep the source alive without blocking an edit waiting for the person.
		lock := ""
		if s.dialect.DriverName() == postgresDriverName {
			lock = " FOR KEY SHARE"
		}
		var entryID int64
		err = tx.QueryRowContext(ctx, `SELECT id FROM daily_note_entries WHERE id = ?`+lock, *input.SourceEntryID).Scan(&entryID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrDailyNoteEntryNotFound
		}
		if err != nil {
			return nil, err
		}
	}
	if input.DryRun {
		result := &PersonReminder{
			PersonID: input.PersonID, PersonName: name, Title: title,
			DueDate: input.DueDate, EffectiveDate: input.DueDate, SourceEntryID: input.SourceEntryID,
		}
		return result, nil
	}
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO person_reminders (person_id, title, due_date, source_entry_id)
            VALUES (?, ?, ?, ?) RETURNING id`, input.PersonID, title, input.DueDate, sourceID).Scan(&id)
	if err != nil {
		return nil, err
	}
	return scanReminder(tx.QueryRowContext(ctx, reminderSelect+" WHERE r.id = ?", id))
}

func (s *Store) ListPersonRemindersContext(ctx context.Context, filter PersonReminderFilter) ([]PersonReminder, error) {
	limit, err := normalizeActivityPage(filter.Limit, filter.Offset)
	if err != nil || filter.PersonID < 0 || filter.DueOnOrBefore != "" && !IsValidLocalDate(filter.DueOnOrBefore) {
		return nil, ErrInvalidPersonReminder
	}
	query := reminderSelect + " WHERE 1 = 1"
	var args []any
	if !filter.IncludeCompleted {
		query += " AND r.completed_at IS NULL"
	}
	if filter.PersonID != 0 {
		query += " AND r.person_id = ?"
		args = append(args, filter.PersonID)
	}
	if filter.DueOnOrBefore != "" {
		query += " AND COALESCE(r.snoozed_until, r.due_date) <= ?"
		args = append(args, filter.DueOnOrBefore)
	}
	query += " ORDER BY COALESCE(r.snoozed_until, r.due_date), r.id LIMIT ? OFFSET ?"
	rows, err := s.db.QueryContext(ctx, query, append(args, limit, filter.Offset)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := []PersonReminder{}
	for rows.Next() {
		r, err := scanReminder(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *r)
	}
	return result, rows.Err()
}

func (s *Store) CompletePersonReminderContext(ctx context.Context, id int64) (*PersonReminder, error) {
	return s.updateReminder(ctx, id, []string{"completed_at = COALESCE(completed_at, CURRENT_TIMESTAMP)"}, nil)
}

func (s *Store) ReopenPersonReminderContext(ctx context.Context, id int64) (*PersonReminder, error) {
	return s.updateReminder(ctx, id, []string{"completed_at = NULL"}, nil)
}

func (s *Store) SnoozePersonReminderContext(ctx context.Context, id int64, until string) (*PersonReminder, error) {
	return s.UpdatePersonReminderContext(ctx, id, PersonReminderUpdate{SetSnoozedUntil: true, SnoozedUntil: &until})
}

func (s *Store) UpdatePersonReminderContext(ctx context.Context, id int64, u PersonReminderUpdate) (*PersonReminder, error) {
	var fields []string
	var args []any
	if u.Title != nil {
		title := strings.TrimSpace(*u.Title)
		if !validReminderTitle(title) {
			return nil, ErrInvalidPersonReminder
		}
		fields = append(fields, "title = ?")
		args = append(args, title)
	}
	if u.DueDate != nil {
		if !IsValidLocalDate(*u.DueDate) {
			return nil, ErrInvalidPersonReminder
		}
		fields = append(fields, "due_date = ?")
		args = append(args, *u.DueDate)
	}
	if u.SetSnoozedUntil {
		if u.SnoozedUntil != nil && !IsValidLocalDate(*u.SnoozedUntil) {
			return nil, ErrInvalidPersonReminder
		}
		fields = append(fields, "snoozed_until = ?")
		args = append(args, u.SnoozedUntil)
	}
	if len(fields) == 0 {
		return nil, ErrInvalidPersonReminder
	}
	return s.updateReminder(ctx, id, fields, args)
}

func (s *Store) updateReminder(ctx context.Context, id int64, fields []string, args []any) (*PersonReminder, error) {
	var result *PersonReminder
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		query := "UPDATE person_reminders SET " + strings.Join(fields, ", ") + ", updated_at = CURRENT_TIMESTAMP WHERE id = ?"
		if _, err := tx.ExecContext(ctx, query, append(args, id)...); err != nil {
			return err
		}
		var err error
		result, err = scanReminder(tx.QueryRowContext(ctx, reminderSelect+" WHERE r.id = ?", id))
		return err
	})
	return result, err
}
