package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/peoplesweep"
	"go.kenn.io/msgvault/internal/personfacts"
	"go.kenn.io/msgvault/internal/store/sweep/ledger"
)

var ErrNoteCaptureNotFound = errors.New("note capture not found")
var ErrNoteCaptureDecision = errors.New("nothing was saved")

type NoteCapture struct {
	ID           int64             `json:"id"`
	PersonID     int64             `json:"person_id"`
	EntryID      int64             `json:"entry_id"`
	Status       string            `json:"status"`
	FailureClass string            `json:"failure_class,omitempty"`
	DroppedCount int               `json:"dropped_count"`
	Items        []NoteCaptureItem `json:"items"`
	CreatedAt    time.Time         `json:"created_at"`
	ReviewedAt   *time.Time        `json:"reviewed_at,omitempty"`
}

type NoteCaptureItem struct {
	CurrentValue string                          `json:"current_value,omitempty"`
	ID           int64                           `json:"id"`
	Proposal     peoplesweep.NoteCaptureProposal `json:"proposal"`
	Decision     string                          `json:"decision"`
	Outcome      string                          `json:"outcome,omitempty"`
	AppliedRef   string                          `json:"applied_ref,omitempty"`
}

type NoteCaptureDecision struct {
	ItemID   int64                            `json:"item_id"`
	Accept   bool                             `json:"accept"`
	Proposal *peoplesweep.NoteCaptureProposal `json:"proposal,omitempty"`
	PersonID *int64                           `json:"person_id,omitempty"`
}

func (s *Store) ReadNoteSnapshot(ctx context.Context, personID, entryID int64) (peoplesweep.NoteSnapshot, error) {
	snap := peoplesweep.NoteSnapshot{PersonID: personID, EntryID: entryID, Current: make(map[string][]peoplesweep.NoteCurrentValue)}
	err := s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		entry, err := loadDailyNoteEntryTx(ctx, tx, entryID)
		if err != nil {
			return err
		}
		if !slices.Contains(entry.PersonIDs, personID) {
			return peoplesweep.ErrNoteCaptureEntryMismatch
		}
		snap.People = entry.PersonIDs
		snap.Input.NoteText, snap.Input.NoteDate = PlainNoteText(entry.Body), entry.LocalDate
		if err := tx.QueryRowContext(ctx, `SELECT revision FROM daily_note_entries WHERE id=?`, entryID).Scan(&snap.Revision); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(display_name,'') FROM persons WHERE id=?`, personID).Scan(&snap.Input.PersonName); err != nil {
			return err
		}
		definitions, err := s.personFactDefinitions(ctx, tx)
		if err != nil {
			return err
		}
		snap.Input.Labels = make(map[string]string, len(definitions))
		for _, def := range definitions {
			snap.Input.Labels[def.Slug] = def.Label
		}
		snap.Input.Catalog, err = personFactCatalog(definitions, true)
		if err != nil {
			return err
		}
		singles := map[string]bool{AttributeSlugContactFrequency: true}
		for _, t := range snap.Input.Catalog.Targets {
			if t.Kind == personfacts.TargetAttribute && t.Cardinality == personfacts.CardinalitySingle && t.Slug != AttributeSlugNotes {
				singles[t.Slug] = true
			}
		}
		values, err := s.listPersonAttributeValuesContext(ctx, tx, personID, PersonAttributeQuery{})
		if err != nil {
			return err
		}
		for _, v := range values {
			if !singles[v.DefinitionSlug] {
				continue
			}
			text, err := v.Value.CanonicalString()
			if err != nil {
				return err
			}
			snap.Current[v.DefinitionSlug] = []peoplesweep.NoteCurrentValue{{ID: v.ID, Text: text}}
		}
		dates, err := s.listPersonDatesTx(ctx, tx, personID, true)
		if err != nil {
			return err
		}
		snap.Current[birthdaySnapshot] = currentBirthdays(dates)
		return nil
	})
	return snap, err
}

const birthdaySnapshot = "date:birthday"

func currentBirthdays(dates []PersonDate) []peoplesweep.NoteCurrentValue {
	var values []peoplesweep.NoteCurrentValue
	for _, d := range dates {
		if d.DateKind == PersonDateBirthday {
			text := d.Date.String()
			if d.DateText != nil {
				text = *d.DateText
			}
			values = append(values, peoplesweep.NoteCurrentValue{ID: d.Envelope.ID, Text: text})
		}
	}
	return values
}

func (s *Store) StartNoteCapture(ctx context.Context, runID string, snap peoplesweep.NoteSnapshot) (int64, error) {
	people, err := json.Marshal(snap.People)
	if err != nil {
		return 0, err
	}
	current, err := json.Marshal(snap.Current, json.Deterministic(true))
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.withTxContext(ctx, func(tx *loggedTx) error {
		if err := s.lockIdentityMutationTxContext(ctx, tx); err != nil {
			return err
		}
		var rev int64
		if err := tx.QueryRowContext(ctx, "SELECT revision FROM daily_note_entries WHERE id=?"+s.dialect.SelectForUpdate(), snap.EntryID).Scan(&rev); errors.Is(err, sql.ErrNoRows) {
			return ErrDailyNoteEntryNotFound
		} else if err != nil {
			return err
		}
		entry, err := loadDailyNoteEntryTx(ctx, tx, snap.EntryID)
		if err != nil {
			return err
		}
		if rev != snap.Revision || !slices.Equal(entry.PersonIDs, snap.People) {
			return peoplesweep.ErrNoteCaptureEntryMismatch
		}
		return tx.QueryRowContext(ctx, `INSERT INTO person_note_captures(person_id,entry_id,sweep_run_id,revision,people_json,snapshot_json,status)
 VALUES (?,?,?,?,?,?,'running') RETURNING id`, snap.PersonID, snap.EntryID, runID, rev, string(people), string(current)).Scan(&id)
	})
	return id, err
}

func (s *Store) FailNoteCapture(ctx context.Context, id int64, class peoplesweep.FailureClass) error {
	_, err := s.db.ExecContext(ctx, s.Rebind("UPDATE person_note_captures SET status='failed',failure_class=? WHERE id=? AND status='running'"), class, id)
	return err
}

func (s *Store) FinishNoteCapture(ctx context.Context, id int64, req peoplesweep.ApplyRequest, items []peoplesweep.NoteCaptureProposal, dropped int) error {
	return s.withTxContext(ctx, func(tx *loggedTx) error {
		core := s.coreTx(tx)
		attempt, err := ledger.LockAttempt(ctx, core, req.AttemptID)
		if err != nil {
			return err
		}
		if !attempt.NoteCapture || attempt.RunID != req.RunID || attempt.Status != peoplesweep.AttemptRunning || len(req.Batches) == 0 {
			return peoplesweep.ErrLeaseLost
		}
		if err := ledger.RequireRunningRun(ctx, core, req.RunID); err != nil {
			return err
		}
		coords, err := ledger.ListCoordinates(ctx, core, req.AttemptID)
		if err != nil {
			return err
		}
		if _, err = attempt.LockUsageAndCheckLease(ctx, core, req.AttemptID, coords, req.Lease); err != nil {
			return err
		}
		if _, err = s.reconcilePersonSweepSuccessBatchesTx(ctx, tx, req); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE person_note_captures SET dropped_count=?,status=CASE WHEN ?=0 THEN 'reviewed' ELSE 'proposed' END,
 reviewed_at=CASE WHEN ?=0 THEN CURRENT_TIMESTAMP ELSE NULL END WHERE id=? AND sweep_run_id=? AND status='running'`, dropped, len(items), len(items), id, req.RunID)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrNoteCaptureNotFound
		}
		for i, p := range items {
			data, err := json.Marshal(p)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO person_note_capture_items(capture_id,ordinal,proposal_json) VALUES(?,?,?)`, id, i+1, string(data)); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, "UPDATE person_sweep_attempts SET status='succeeded',completed_at=? WHERE id=?", s.dialect.TimestampParam(req.CompletedAt), req.AttemptID); err != nil {
			return err
		}
		return ledger.RefreshUsage(ctx, core, req.AttemptID, req.RunID)
	})
}

type captureState struct {
	NoteCapture

	current map[string][]peoplesweep.NoteCurrentValue
	note    *DailyNoteEntry
}

func (s *Store) captureStateTx(ctx context.Context, tx *loggedTx, id int64, lock bool) (*captureState, error) {
	c := &captureState{}
	var revision int64
	var people, snapshot string
	suffix := ""
	if lock {
		suffix = s.dialect.SelectForUpdate()
	}
	err := tx.QueryRowContext(ctx, `SELECT id,person_id,entry_id,status,failure_class,dropped_count,created_at,reviewed_at,revision,people_json,snapshot_json
 FROM person_note_captures WHERE id=?`+suffix, id).Scan(&c.ID, &c.PersonID, &c.EntryID, &c.Status, &c.FailureClass, &c.DroppedCount, &c.CreatedAt, &c.ReviewedAt, &revision, &people, &snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoteCaptureNotFound
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal([]byte(snapshot), &c.current); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT ordinal,proposal_json,decision,outcome,applied_ref FROM person_note_capture_items WHERE capture_id=? ORDER BY ordinal`+suffix, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var item NoteCaptureItem
		var data string
		if err := rows.Scan(&item.ID, &data, &item.Decision, &item.Outcome, &item.AppliedRef); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(data), &item.Proposal); err != nil {
			return nil, err
		}
		key := item.Proposal.Slug
		if item.Proposal.Kind == peoplesweep.NoteCaptureContactFrequency {
			key = AttributeSlugContactFrequency
		}
		if item.Proposal.DateKind == "birthday" {
			key = birthdaySnapshot
		}
		var texts []string
		for _, value := range c.current[key] {
			texts = append(texts, value.Text)
		}
		item.CurrentValue = strings.Join(texts, ", ")
		c.Items = append(c.Items, item)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if c.Status == "proposed" {
		var now int64
		if err := tx.QueryRowContext(ctx, "SELECT revision FROM daily_note_entries WHERE id=?"+suffix, c.EntryID).Scan(&now); err != nil {
			return nil, err
		}
		c.note, err = loadDailyNoteEntryTx(ctx, tx, c.EntryID)
		if err != nil {
			return nil, err
		}
		var ids []int64
		if err = json.Unmarshal([]byte(people), &ids); err != nil {
			return nil, err
		}
		if revision != now || !slices.Equal(ids, c.note.PersonIDs) {
			c.Status = "stale"
		}
	}
	return c, nil
}

func (s *Store) GetNoteCaptureContext(ctx context.Context, id int64) (*NoteCapture, error) {
	var result *NoteCapture
	err := s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		c, err := s.captureStateTx(ctx, tx, id, false)
		if err == nil {
			result = &c.NoteCapture
		}
		return err
	})
	return result, err
}

func (s *Store) ListPersonNoteCapturesContext(ctx context.Context, personID int64, status string, limit int) ([]NoteCapture, error) {
	if limit <= 0 || limit > DailyNoteMaxLimit {
		limit = DailyNoteDefaultLimit
	}
	var result []NoteCapture
	err := s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		query := "SELECT c.id FROM person_note_captures c WHERE c.person_id = ?"
		args := []any{personID}
		switch status {
		case "proposed", "stale":
			// A linked person can be deleted without changing the note revision.
			people := "json_group_array(person_id ORDER BY person_id)"
			if s.IsPostgreSQL() {
				people = "array_to_json(array_agg(person_id ORDER BY person_id))::text"
			}
			query += " AND c.status = 'proposed' AND "
			if status == "stale" {
				query += "NOT "
			}
			query += `EXISTS (SELECT 1 FROM daily_note_entries e WHERE e.id = c.entry_id
				AND e.revision = c.revision AND c.people_json = (SELECT ` + people + `
				FROM daily_note_entry_persons WHERE entry_id = e.id))`
		case "":
		default:
			query += " AND c.status = ?"
			args = append(args, status)
		}
		ids, err := personMergeRowIDsTx(ctx, tx, query+" ORDER BY c.id DESC LIMIT ?", append(args, limit)...)
		if err != nil {
			return err
		}
		for _, id := range ids {
			c, err := s.captureStateTx(ctx, tx, id, false)
			if err != nil {
				return err
			}
			result = append(result, c.NoteCapture)
		}
		return nil
	})
	return result, err
}

// DecideNoteCaptureContext validates the whole selection before committing each
// decision separately. A retry skips the items already committed.
func (s *Store) DecideNoteCaptureContext(ctx context.Context, id int64, decisions []NoteCaptureDecision) (*NoteCapture, error) {
	capture, err := s.GetNoteCaptureContext(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(decisions) == 0 {
		return nil, fmt.Errorf("%w: choose at least one item to accept or reject", ErrNoteCaptureDecision)
	}
	var input *peoplesweep.NoteCaptureInput
	seen := make(map[int64]bool)
	for _, d := range decisions {
		if d.ItemID < 1 || d.ItemID > int64(len(capture.Items)) || capture.Items[d.ItemID-1].ID != d.ItemID {
			return nil, fmt.Errorf("%w: capture %d has no item %d", ErrNoteCaptureDecision, id, d.ItemID)
		}
		if seen[d.ItemID] {
			return nil, fmt.Errorf("%w: item %d is listed twice", ErrNoteCaptureDecision, d.ItemID)
		}
		seen[d.ItemID] = true
		item := capture.Items[d.ItemID-1]
		if item.Decision != "pending" {
			continue
		}
		p := item.Proposal
		if d.PersonID != nil && (!d.Accept || p.Kind != peoplesweep.NoteCaptureMention) {
			return nil, fmt.Errorf("%w: item %d can't take a person; only an accepted mention can", ErrNoteCaptureDecision, d.ItemID)
		}
		if d.Accept && p.Kind == peoplesweep.NoteCaptureMention {
			if d.PersonID == nil || *d.PersonID <= 0 {
				return nil, fmt.Errorf("%w: item %d mentions someone, so say who: %d=<person-id> on the command line, or person_id in the API", ErrNoteCaptureDecision, d.ItemID, d.ItemID)
			}
			if _, err := s.GetPersonContext(ctx, *d.PersonID); err != nil {
				return nil, err
			}
		}
		if d.Proposal != nil && (p.Kind != d.Proposal.Kind || p.Quote != d.Proposal.Quote || p.TargetKey != d.Proposal.TargetKey || p.DateKind != d.Proposal.DateKind) {
			return nil, fmt.Errorf("%w: keep the kind, quote, target_key and date_kind of item %d unchanged", ErrNoteCaptureDecision, d.ItemID)
		}
		if d.Proposal != nil && capture.Status != "stale" {
			if input == nil {
				snap, err := s.ReadNoteSnapshot(ctx, capture.PersonID, capture.EntryID)
				if err != nil {
					return nil, err
				}
				input = &snap.Input
			}
			edited := *d.Proposal
			if _, ok := edited.Validate(*input); !ok || (edited.Kind == peoplesweep.NoteCaptureReminder && !validReminderTitle(edited.Title)) {
				return nil, fmt.Errorf("%w: invalid proposal for item %d", ErrNoteCaptureDecision, d.ItemID)
			}
		}
	}
	for _, d := range decisions {
		err = retryContendedWriteErr(ctx, s, "decide note capture", func() error {
			return s.withTxContext(ctx, func(tx *loggedTx) error { return s.decideCaptureTx(ctx, tx, id, d) })
		})
		if err != nil {
			return nil, err
		}
	}
	return s.GetNoteCaptureContext(ctx, id)
}

const (
	captureChanged = "changed_since_capture"
	captureInvalid = "invalid"
	capturePresent = "already_present"
	captureSaved   = "saved"
)

func (s *Store) decideCaptureTx(ctx context.Context, tx *loggedTx, id int64, d NoteCaptureDecision) error {
	if err := s.lockIdentityMutationTxContext(ctx, tx); err != nil {
		return err
	}
	c, err := s.captureStateTx(ctx, tx, id, true)
	if err != nil {
		return err
	}
	if d.ItemID > int64(len(c.Items)) || c.Items[d.ItemID-1].ID != d.ItemID {
		return ErrNoteCaptureDecision
	}
	item := c.Items[d.ItemID-1]
	if item.Decision != "pending" {
		return nil
	}
	item.Decision = "rejected"
	if d.Accept {
		item.Decision = "failed"
		if c.Status == "stale" {
			item.Outcome = captureChanged
		} else {
			proposal := item.Proposal
			if d.Proposal != nil {
				proposal = *d.Proposal
			}
			item.Outcome, item.AppliedRef, err = s.applyNoteProposalTx(ctx, tx, c, &proposal, d.PersonID)
			if err != nil {
				return err
			}
			if item.Outcome == captureSaved || item.Outcome == capturePresent {
				item.Proposal = proposal
				item.Decision = "accepted"
			}
		}
	}
	data, err := json.Marshal(item.Proposal)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE person_note_capture_items SET decision=?,outcome=?,applied_ref=?,proposal_json=?,decided_at=CURRENT_TIMESTAMP
 WHERE capture_id=? AND ordinal=?`, item.Decision, item.Outcome, item.AppliedRef, string(data), id, item.ID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE person_note_captures SET status='reviewed',reviewed_at=CURRENT_TIMESTAMP WHERE id=?
 AND NOT EXISTS(SELECT 1 FROM person_note_capture_items WHERE capture_id=? AND decision='pending')`, id, id)
	return err
}

func (s *Store) applyNoteProposalTx(ctx context.Context, tx *loggedTx, c *captureState, p *peoplesweep.NoteCaptureProposal, person *int64) (string, string, error) {
	in := peoplesweep.NoteCaptureInput{NoteText: PlainNoteText(c.note.Body), NoteDate: c.note.LocalDate}
	if p.Kind == peoplesweep.NoteCaptureAttribute {
		catalog, err := s.buildPersonFactCatalogContext(ctx, tx, true)
		if err != nil {
			return "", "", err
		}
		in.Catalog = catalog
	}
	value, ok := p.Validate(in)
	if !ok {
		return captureInvalid, "", nil
	}
	ref := fmt.Sprintf("daily_note_entry:%d", c.EntryID)
	env := ValueEnvelopeInput{Source: ProvenanceUser, SourceRef: &ref}
	if err := ensureProfilePersonTx(ctx, tx, c.PersonID); err != nil {
		return "", "", err
	}
	switch p.Kind {
	case peoplesweep.NoteCaptureAttribute, peoplesweep.NoteCaptureContactFrequency:
		return s.applyNoteAttributeTx(ctx, tx, c, *p, value, ref)
	case peoplesweep.NoteCaptureDate:
		return s.applyNoteDateTx(ctx, tx, c, *p, env)
	case peoplesweep.NoteCaptureCategory:
		category, err := s.addPersonCategoryTx(ctx, tx, c.PersonID, PersonCategoryInput{OriginalValue: p.Value, Envelope: env})
		if errors.Is(err, ErrPersonCategoryDuplicate) {
			return capturePresent, "", nil
		}
		if err != nil {
			return "", "", err
		}
		return captureSaved, fmt.Sprintf("person_category:%d", category.Envelope.ID), s.bumpPersonRevisionsTx(ctx, tx, c.PersonID)
	case peoplesweep.NoteCaptureReminder:
		if !validReminderTitle(p.Title) {
			return captureInvalid, "", nil
		}
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM person_reminders WHERE person_id=? AND completed_at IS NULL AND title=? AND due_date=? ORDER BY id LIMIT 1`, c.PersonID, p.Title, p.DueDate).Scan(&id)
		if err == nil {
			return capturePresent, fmt.Sprintf("person_reminder:%d", id), nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", "", err
		}
		r, err := s.createPersonReminderTx(ctx, tx, PersonReminderInput{PersonID: c.PersonID, SourceEntryID: &c.EntryID, DueDate: p.DueDate, Title: p.Title}, p.Title)
		if err != nil {
			return "", "", err
		}
		return captureSaved, fmt.Sprintf("person_reminder:%d", r.ID), nil
	case peoplesweep.NoteCaptureMention:
		link := fmt.Sprintf("person:%d", *person)
		if slices.Contains(c.note.PersonIDs, *person) {
			return capturePresent, link, nil
		}
		entry, err := s.updateDailyNoteEntryTx(ctx, tx, c.EntryID, DailyNoteEntryUpdate{PersonIDs: append(c.note.PersonIDs, *person)})
		if err != nil {
			return "", "", err
		}
		people, err := json.Marshal(entry.PersonIDs)
		if err != nil {
			return "", "", err
		}
		_, err = tx.ExecContext(ctx, "UPDATE person_note_captures SET revision=revision+1,people_json=? WHERE id=?", string(people), c.ID)
		return captureSaved, link, err
	}
	return captureInvalid, "", nil
}

func (s *Store) applyNoteAttributeTx(ctx context.Context, tx *loggedTx, c *captureState, p peoplesweep.NoteCaptureProposal, normalized *personfacts.NormalizedValue, ref string) (string, string, error) {
	slug := p.Slug
	if p.Kind == peoplesweep.NoteCaptureContactFrequency {
		slug = AttributeSlugContactFrequency
	}
	def, err := s.lockPersonAttributeDefinitionTx(ctx, tx, c.PersonID, slug)
	if err != nil {
		return "", "", err
	}
	value := AttributeValue{Type: AttributeValueInteger, Integer: &p.Days}
	if normalized != nil {
		value, err = personFactAttributeValueFromNormalized(*def, *normalized)
		if err != nil {
			return "", "", err
		}
	}
	text, err := value.CanonicalString()
	if err != nil {
		return "", "", err
	}
	rows, err := s.listPersonAttributeValuesContext(ctx, tx, c.PersonID, PersonAttributeQuery{DefinitionSlug: slug})
	if err != nil {
		return "", "", err
	}
	for _, row := range rows {
		current, err := row.Value.CanonicalString()
		if err != nil {
			return "", "", err
		}
		if text == current {
			return capturePresent, fmt.Sprintf("person_attribute_value:%d", row.ID), nil
		}
	}
	input := PersonAttributeValueInput{PersonID: c.PersonID, DefinitionSlug: slug, Value: value, Source: ProvenanceUser, SourceRef: &ref, Actor: new("note-capture")}
	if def.Cardinality == AttributeCardinalitySingle {
		var expected int64
		if previous := c.current[slug]; len(previous) > 0 {
			expected = previous[0].ID
		}
		input.ExpectedValueID = &expected
	}
	write, err := s.writePersonAttributeTx(ctx, tx, *def, input, time.Now().UTC())
	if errors.Is(err, ErrAttributeValueConflict) {
		return captureChanged, "", nil
	}
	if errors.Is(err, ErrAttributeValueInvalid) {
		return captureInvalid, "", nil
	}
	if err != nil {
		return "", "", err
	}
	return captureSaved, fmt.Sprintf("person_attribute_value:%d", write.Value.ID), nil
}

func (s *Store) applyNoteDateTx(ctx context.Context, tx *loggedTx, c *captureState, p peoplesweep.NoteCaptureProposal, env ValueEnvelopeInput) (string, string, error) {
	dates, err := s.listPersonDatesTx(ctx, tx, c.PersonID, true)
	if err != nil {
		return "", "", err
	}
	birthday := p.DateKind == "birthday"
	current := currentBirthdays(dates)
	input := PersonDateInput{DateKind: PersonDateKind(p.DateKind), Date: PartialDate{Year: p.Year, Month: &p.Month, Day: &p.Day}, Envelope: env}
	input.OriginalValue = fmt.Sprintf("%s %d", time.Month(p.Month), p.Day)
	if p.Year != nil {
		input.OriginalValue += fmt.Sprintf(", %04d", *p.Year)
	}
	if p.DateLabel != "" {
		input.Label = &p.DateLabel
	}
	for _, date := range dates {
		if p.Year == nil {
			date.Date.Year = nil
		}
		if date.DateKind == input.DateKind && date.Date.String() == input.Date.String() && ((!birthday && personFactStringValue(date.Label) == p.DateLabel) || (birthday && len(current) == 1)) {
			return capturePresent, fmt.Sprintf("person_date:%d", date.Envelope.ID), nil
		}
	}
	if birthday {
		if !slices.Equal(current, c.current[birthdaySnapshot]) {
			return captureChanged, "", nil
		}
		for _, old := range current {
			if err := s.supersedePersonDateTx(ctx, tx, c.PersonID, old.ID, nil); err != nil {
				return "", "", err
			}
		}
	}
	date, err := s.addPersonDateTx(ctx, tx, c.PersonID, input)
	if err != nil {
		return "", "", err
	}
	return captureSaved, fmt.Sprintf("person_date:%d", date.Envelope.ID), s.bumpPersonRevisionsTx(ctx, tx, c.PersonID)
}
