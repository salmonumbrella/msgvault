package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"iter"
	"strings"
	"time"
	"unicode/utf8"

	"go.kenn.io/msgvault/internal/peoplesweep"
	"go.kenn.io/msgvault/internal/vector/preprocess"
)

// CommitmentQuery selects unread messages or, with Now set, open promises.
type CommitmentQuery struct {
	// Since limits selection to messages sent or due within the window.
	Since time.Time
	// MessageIDs selects those of these messages that are still unread.
	MessageIDs []int64
	// Now decides whether a snoozed promise is open again.
	Now time.Time
}

// CommitmentMessage is one live message with the promises already read from it.
// It names no counterparty: who a promise involves depends on current identity
// links, so readers work that out each time.
type CommitmentMessage struct {
	LoopMessage

	ConversationType string
	SourceType       string
	GroupChat        bool
	Promises         []peoplesweep.CommitmentPromise
}

// CommitmentMessagesContext yields unread messages newest first, or messages
// with open promises oldest first.
func (s *Store) CommitmentMessagesContext(ctx context.Context, q CommitmentQuery) iter.Seq2[CommitmentMessage, error] {
	return func(yield func(CommitmentMessage, error) bool) {
		owners, err := s.loopOwnerIdentities(ctx)
		var rows []CommitmentMessage
		if err == nil {
			rows, err = s.commitmentRows(ctx, q)
		}
		if err != nil {
			yield(CommitmentMessage{}, err)
			return
		}
		for start := 0; start < len(rows); start += loopChunkConversations {
			chunk, err := s.hydrateCommitments(ctx, rows[start:min(start+loopChunkConversations, len(rows))], owners)
			if err != nil {
				yield(CommitmentMessage{}, err)
				return
			}
			for _, m := range chunk {
				if !yield(m, nil) {
					return
				}
			}
		}
	}
}

func (s *Store) commitmentRows(ctx context.Context, q CommitmentQuery) ([]CommitmentMessage, error) {
	live := `(messages.list_id IS NULL OR messages.list_id = '') AND ` + FullMessageWhere("messages") + ` AND ` + s.loopLiveMessageSQL("messages", "sources")
	sent := s.loopTimeKey("messages.sent_at")
	var query string
	var args []any
	if q.Now.IsZero() {
		selected := sent + ` >= ` + s.loopTimeKey("?")
		if len(q.MessageIDs) > 0 {
			var marks string
			marks, args = sortedIDPlaceholders(q.MessageIDs)
			selected = `messages.id IN (` + marks + `)`
		} else {
			selected = "(" + selected + " OR mc.last_due_on >= ?)"
			args = append(args, s.dialect.TimestampParam(q.Since), q.Since.Format(time.DateOnly))
		}
		query = `SELECT messages.id, c.id, c.conversation_type, sources.source_type, '[]' FROM messages
			JOIN conversations c ON c.id = messages.conversation_id
			JOIN sources ON sources.id = messages.source_id
			LEFT JOIN message_commitments mc ON mc.message_id = messages.id
			WHERE ` + selected + ` AND c.conversation_type IN ('email_thread', 'direct_chat') AND ` + live + `
				AND mc.promises IS NULL
			ORDER BY ` + sent + ` DESC, messages.id DESC`
	} else {
		query = `SELECT messages.id, c.id, c.conversation_type, sources.source_type, mc.promises FROM message_commitments mc
			JOIN messages ON messages.id = mc.message_id
			JOIN conversations c ON c.id = messages.conversation_id
			JOIN sources ON sources.id = messages.source_id
			LEFT JOIN commitment_decisions d ON d.message_id = messages.id
			WHERE mc.promises <> '[]' AND (` + sent + ` > ` + s.loopTimeKey("?") + ` OR mc.last_due_on > ?)
				AND c.conversation_type IN ('email_thread', 'direct_chat')
				AND (d.message_id IS NULL OR (d.state = 'snoozed' AND ` + s.loopTimeKey("d.snoozed_until") + ` <= ` + s.loopTimeKey("?") + `))
				AND ` + live + `
			ORDER BY ` + sent + `, messages.id`
		args = append(args, s.dialect.TimestampParam(q.Since), q.Since.Format(time.DateOnly), s.dialect.TimestampParam(q.Now))
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list commitment messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []CommitmentMessage
	for rows.Next() {
		var m CommitmentMessage
		var promises string
		if err := rows.Scan(&m.ID, &m.ConversationID, &m.ConversationType, &m.SourceType, &promises); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(promises), &m.Promises); err != nil {
			return nil, fmt.Errorf("decode promises of message %d: %w", m.ID, err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) hydrateCommitments(ctx context.Context, rows []CommitmentMessage, owners loopOwners) ([]CommitmentMessage, error) {
	ids := make([]int64, len(rows))
	var direct []int64
	for i, m := range rows {
		ids[i] = m.ID
		if m.ConversationType == string(MessageExportConversationDirectChat) {
			direct = append(direct, m.ConversationID)
		}
	}
	messages, err := s.loopMessages(ctx, ids, owners)
	if err != nil {
		return nil, err
	}
	groups, err := s.loopGroupChats(ctx, direct, owners)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]LoopMessage, len(messages))
	for _, m := range messages {
		byID[m.ID] = m
	}
	out := make([]CommitmentMessage, 0, len(rows))
	for _, row := range rows {
		if message, ok := byID[row.ID]; ok {
			row.LoopMessage, row.GroupChat = message, groups[row.ConversationID]
			out = append(out, row)
		}
	}
	return out, nil
}

// SaveCommitmentReads records what a sweep read from each message, including
// messages with no promise, so no later sweep reads them again. A message
// whose text changed during the provider call is left unread.
func (s *Store) SaveCommitmentReads(ctx context.Context, reads []peoplesweep.CommitmentRead) error {
	return s.saveMessageReads(ctx, reads, func(ctx context.Context, tx *loggedTx, read peoplesweep.CommitmentRead) error {
		return savePromisesTx(ctx, tx, read.MessageID, read.Promises)
	})
}

func (s *Store) saveMessageReads(ctx context.Context, reads []peoplesweep.CommitmentRead, save func(context.Context, *loggedTx, peoplesweep.CommitmentRead) error) error {
	return s.withSourceMaintenanceGateContext(ctx, func(tx *loggedTx) error {
		for _, read := range reads {
			body, err := s.lockCommitmentBodyTx(ctx, tx, read.MessageID)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("check commitment message %d: %w", read.MessageID, err)
			}
			if CommitmentBodyHash(body) != read.BodySHA256 {
				continue
			}
			if err := save(ctx, tx, read); err != nil {
				return err
			}
		}
		return nil
	})
}

// CommitmentBodyHash identifies the exact text a sweep read.
func CommitmentBodyHash(body string) string {
	return sweepSHA256(body)
}

// SetCommitmentDecisionContext marks a message's promises done, snoozed, or
// open. It reports false when no promise was read from the message.
func (s *Store) SetCommitmentDecisionContext(ctx context.Context, messageID int64, state string, until *time.Time) (bool, error) {
	found := false
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		if err := s.lockSyncMaintenanceGate(ctx, tx); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM message_commitments
			WHERE message_id = ? AND promises <> '[]')`, messageID).Scan(&found); err != nil || !found {
			return err
		}
		if state == LoopStateOpen {
			_, err := tx.ExecContext(ctx, `DELETE FROM commitment_decisions WHERE message_id = ?`, messageID)
			return err
		}
		var deadline any
		if until != nil {
			deadline = s.dialect.TimestampParam(until.UTC())
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO commitment_decisions(message_id, state, snoozed_until) VALUES (?, ?, ?)
			ON CONFLICT (message_id) DO UPDATE SET state = excluded.state, snoozed_until = excluded.snoozed_until`,
			messageID, state, deadline)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("store commitment decision: %w", err)
	}
	return found, nil
}

// TrackedPersonIDsContext lists the people a sweep may read messages for.
func (s *Store) TrackedPersonIDsContext(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT person_id FROM person_tracking ORDER BY person_id`)
	if err != nil {
		return nil, fmt.Errorf("list tracked people: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanInt64Rows(rows)
}

// ReserveCommitmentBudget counts one provider call against the same limits as
// the rest of the sweep before it is sent.
func (s *Store) ReserveCommitmentBudget(ctx context.Context, r peoplesweep.CommitmentReservation) error {
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO person_sweep_daily_usage (utc_day, updated_at)
			VALUES (?, `+s.dialect.Now()+`) ON CONFLICT (utc_day) DO NOTHING`, r.UTCDate); err != nil {
			return err
		}
		day, err := s.lockPersonSweepDailyUsage(ctx, tx, r.UTCDate)
		if err != nil {
			return err
		}
		person, run, err := personSweepBudgetUsageTx(ctx, tx, r.RunID, r.PersonID)
		if err != nil {
			return err
		}
		if run, err = addPersonSweepUsage(run, r.RunUsage); err != nil {
			return err
		}
		if person, err = addPersonSweepUsage(person, r.PersonUsage); err != nil {
			return err
		}
		if err := enforcePersonSweepBudget(person, run, day, r.Estimate, r.Budget); err != nil {
			return err
		}
		return s.adjustPersonSweepDailyUsage(ctx, tx, r.UTCDate, r.Estimate, peoplesweep.Usage{})
	})
	if err != nil {
		return fmt.Errorf("reserve commitment budget: %w", err)
	}
	return nil
}

// SettleCommitmentBudget replaces a reservation with what the call used.
func (s *Store) SettleCommitmentBudget(ctx context.Context, utcDate string, reserved, actual peoplesweep.Usage) error {
	return s.withTxContext(ctx, func(tx *loggedTx) error {
		return s.adjustPersonSweepDailyUsage(ctx, tx, utcDate, negatePersonSweepUsage(reserved), actual)
	})
}

// MaskReplyQuotes preserves bytes, not rune counts. Locate each start in
// the original body, then check the same bytes in both texts.
func commitmentsMatchBody(body string, promises []peoplesweep.CommitmentPromise) bool {
	authored := preprocess.MaskReplyQuotes(body)
	for _, p := range promises {
		if p.Start < 0 || p.End <= p.Start || p.End-p.Start != int64(utf8.RuneCountInString(p.Quote)) {
			return false
		}
		i := 0
		for range p.Start {
			_, size := utf8.DecodeRuneInString(body[i:])
			if size == 0 {
				return false
			}
			i += size
		}
		if !strings.HasPrefix(body[i:], p.Quote) || !strings.HasPrefix(authored[i:], p.Quote) {
			return false
		}
	}
	return true
}

// copyCommitmentsTx transfers a reading only if every citation still fits.
// Otherwise retain the deadline so even an old survivor can be read again.
func (s *Store) copyCommitmentsTx(ctx context.Context, tx *loggedTx, from, into int64) error {
	var promises, due sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT promises, last_due_on
		FROM message_commitments WHERE message_id = ?
		AND (promises IS NULL OR promises <> '[]')`, from).Scan(&promises, &due)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if promises.Valid {
		body, err := s.lockCommitmentBodyTx(ctx, tx, into)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var saved []peoplesweep.CommitmentPromise
		if err := json.Unmarshal([]byte(promises.String), &saved); err != nil {
			return fmt.Errorf("decode promises of message %d: %w", from, err)
		}
		promises.Valid = err == nil && commitmentsMatchBody(body, saved)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO message_commitments(message_id, promises, last_due_on)
		VALUES (?, ?, ?) ON CONFLICT (message_id) DO UPDATE SET promises = excluded.promises,
		last_due_on = CASE WHEN message_commitments.last_due_on > COALESCE(excluded.last_due_on, '')
			THEN message_commitments.last_due_on ELSE excluded.last_due_on END
		WHERE message_commitments.promises IS NULL
			OR (message_commitments.promises = '[]' AND excluded.promises IS NOT NULL)`, into, promises, due)
	return err
}

func savePromisesTx(ctx context.Context, tx *loggedTx, id int64, promises []peoplesweep.CommitmentPromise) error {
	if promises == nil {
		promises = []peoplesweep.CommitmentPromise{}
	}
	var lastDue string
	for _, promise := range promises {
		if promise.DueOn != nil {
			lastDue = max(lastDue, *promise.DueOn)
		}
	}
	encoded, err := json.Marshal(promises)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO message_commitments(message_id, promises, last_due_on) VALUES (?, ?, ?)
				ON CONFLICT (message_id) DO UPDATE SET promises = excluded.promises,
				last_due_on = excluded.last_due_on`, id, string(encoded), lastDue); err != nil {
		return fmt.Errorf("save promises of message %d: %w", id, err)
	}
	return nil
}

// Hold the body stable through the citation write. A later edit then
// invalidates the saved reading even if this is the first one.
func (s *Store) lockCommitmentBodyTx(ctx context.Context, tx *loggedTx, id int64) (string, error) {
	var body sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT body_text FROM message_bodies WHERE message_id = ?`+
		s.dialect.SelectForUpdate(), id).Scan(&body)
	return body.String, err
}
