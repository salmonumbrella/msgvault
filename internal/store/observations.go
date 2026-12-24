package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/peoplesweep"
	"go.kenn.io/msgvault/internal/vector/preprocess"
)

type PersonObservation struct {
	peoplesweep.Observation

	MessageID int64     `json:"message_id"`
	SaidAt    time.Time `json:"said_at"`
}

// observationSQL joins each message to the person who wrote it, as linked now, so
// merges and splits need no repair. Tracking is left to the caller: it limits what
// is sent, not what is listed.
func (s *Store) observationSQL(ctx context.Context, listing bool) (string, []any) {
	eligible, args := s.personSweepEligibleSQL(ctx)
	trusted, types := personSweepAuthenticatedSenderPredicate()
	from := " FROM messages m LEFT JOIN message_observations o ON o.message_id=m.id"
	if listing {
		// CROSS JOIN makes SQLite start from the saved observations, not from every message.
		from = " FROM message_observations o CROSS JOIN messages m"
	}
	return from + ` JOIN sources src ON src.id=m.source_id
JOIN conversations c ON c.id=m.conversation_id
JOIN person_participants pp ON pp.participant_id=COALESCE(m.sender_id,
 (SELECT MIN(fr.participant_id) FROM message_recipients fr WHERE fr.message_id=m.id AND fr.recipient_type='from' HAVING MIN(fr.participant_id)=MAX(fr.participant_id)))
WHERE c.conversation_type IN ('direct_chat','group_chat') AND NOT COALESCE(m.is_from_me,FALSE)
AND NOT EXISTS (SELECT 1 FROM person_participants own
 WHERE own.person_id=pp.person_id AND own.participant_id IN (` + OwnerParticipantIDsSQL() + `))
AND m.sent_at IS NOT NULL AND m.message_type NOT IN ('email','calendar_event','meeting_transcript','synctech_sms_call')
AND ` + eligible + ` AND ` + trusted, append(args, types...)
}

func (s *Store) UnreadObservations(ctx context.Context, since time.Time) (map[int64][]int64, error) {
	from, args := s.observationSQL(ctx, false)
	sent := s.loopTimeKey("m.sent_at")
	rows, err := s.db.QueryContext(ctx, `SELECT pp.person_id,m.id`+from+`
 AND EXISTS (SELECT 1 FROM person_tracking t WHERE t.person_id=pp.person_id)
 AND o.observations IS NULL AND (o.message_id IS NOT NULL OR `+sent+` >= `+s.loopTimeKey("?")+`)
 ORDER BY `+sent+` DESC,m.id DESC`, append(args, s.dialect.TimestampParam(since))...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64][]int64{}
	for rows.Next() {
		var person, id int64
		if err := rows.Scan(&person, &id); err != nil {
			return nil, err
		}
		out[person] = append(out[person], id)
	}
	return out, rows.Err()
}

func (s *Store) ObservationSources(ctx context.Context, q peoplesweep.CommitmentQuery) ([]peoplesweep.CommitmentSource, []int64, error) {
	after, before, err := sweepDateBounds(q.SourceSince, q.SourceUntil)
	if err != nil {
		return nil, nil, err
	}
	batch := peoplesweep.CommitmentBatch{MaxItems: q.MaxItems, MaxBytes: q.MaxBytes}
	from, args := s.observationSQL(ctx, false)
	ids := q.MessageIDs
	for len(ids) > 0 {
		page := ids[:min(len(ids), q.MaxItems, 200)]
		times := map[int64]time.Time{}
		err := queryInChunksContext(ctx, s.db, page, append(args, q.PersonID), `SELECT m.id,m.sent_at`+strings.ReplaceAll(from, "%", "%%")+` AND pp.person_id=? AND o.observations IS NULL AND m.id IN (%s)`, func(rows *loggedRows) error {
			var id int64
			var at time.Time
			if err := rows.Scan(&id, &at); err != nil {
				return err
			}
			if (after == nil || !at.Before(*after)) && (before == nil || at.Before(*before)) {
				times[id] = at
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		details, err := s.loopMessageDetails(ctx, page)
		if err != nil {
			return nil, nil, err
		}
		for i, id := range page {
			at, ok := times[id]
			if !ok || details[id].Forwarded || strings.HasPrefix(details[id].Snippet, "[shared link] ") {
				continue
			}
			body, err := s.GetMessageBodyText(ctx, id)
			if err != nil {
				return nil, nil, err
			}
			if body == "" {
				continue
			}
			authored := preprocess.MaskReplyQuotes(body)
			hash := CommitmentBodyHash(body)
			if strings.TrimSpace(authored) == "" {
				// Nothing here is the sender's own text. Save an empty read so the
				// message is skipped until its text changes.
				if err := s.SaveObservationReads(ctx, []peoplesweep.CommitmentRead{{MessageID: id, BodySHA256: hash}}); err != nil {
					return nil, nil, err
				}
				continue
			}
			fits, err := batch.Add(peoplesweep.CommitmentSource{
				MessageID: id, SentAt: at, Body: body, Authored: authored, BodySHA256: hash,
			})
			if err != nil {
				return nil, nil, err
			}
			if !fits {
				return batch.Sources, ids[i:], nil
			}
			if len(batch.Sources) == q.MaxItems {
				return batch.Sources, ids[i+1:], nil
			}
		}
		ids = ids[len(page):]
	}
	return batch.Sources, nil, nil
}

func (s *Store) SaveObservationReads(ctx context.Context, reads []peoplesweep.CommitmentRead) error {
	return s.saveMessageReads(ctx, reads, func(ctx context.Context, tx *loggedTx, read peoplesweep.CommitmentRead) error {
		data, err := json.Marshal(read.Observations)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO message_observations(message_id,observations) VALUES (?,?) ON CONFLICT(message_id) DO UPDATE SET observations=excluded.observations`, read.MessageID, string(data))
		return err
	})
}

func (s *Store) PersonObservations(ctx context.Context, personID int64, includeSensitive bool) ([]PersonObservation, error) {
	query, args := s.personObservationsQuery(ctx, personID)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []PersonObservation{}
	for rows.Next() {
		var row PersonObservation
		var raw string
		if err := rows.Scan(&row.MessageID, &row.SaidAt, &raw); err != nil {
			return nil, err
		}
		var observations []peoplesweep.Observation
		if err := json.Unmarshal([]byte(raw), &observations); err != nil {
			return nil, err
		}
		for _, o := range observations {
			if !o.Sensitive || includeSensitive {
				row.Observation = o
				out = append(out, row)
			}
		}
	}
	return out, rows.Err()
}

func (s *Store) scheduleObservationTx(ctx context.Context, tx *loggedTx, from, into int64) error {
	var raw sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT observations FROM message_observations
		WHERE message_id=? AND (observations IS NULL OR observations <> '[]')`, from).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if raw.Valid {
		body, err := s.lockCommitmentBodyTx(ctx, tx, into)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var saved []peoplesweep.Observation
		if err := json.Unmarshal([]byte(raw.String), &saved); err != nil {
			return err
		}
		source := peoplesweep.CommitmentSource{Body: body, Authored: preprocess.MaskReplyQuotes(body)}
		raw.Valid = err == nil && source.MatchesObservations(saved)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO message_observations(message_id, observations)
		VALUES (?, ?) ON CONFLICT(message_id) DO UPDATE SET observations=excluded.observations
		WHERE message_observations.observations IS NULL OR message_observations.observations='[]'`, into, raw)
	return err
}

func (s *Store) personObservationsQuery(ctx context.Context, personID int64) (string, []any) {
	from, args := s.observationSQL(ctx, true)
	return `SELECT m.id,m.sent_at,o.observations` + from + ` AND pp.person_id=? AND o.message_id=m.id AND o.observations <> '[]' ORDER BY ` + s.loopTimeKey("m.sent_at") + ` DESC,m.id DESC`, append(args, personID)
}
