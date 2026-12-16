package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/personfacts"
)

const TriageCategoryUnsolicited = "unsolicited"

// MessageUnsolicited describes an explicit local evaluation, if one exists.
type MessageUnsolicited struct {
	MessageID             int64      `json:"message_id"`
	Evaluated             bool       `json:"evaluated"`
	Label                 string     `json:"label,omitempty" enum:"unsolicited,not_unsolicited"`
	Reason                string     `json:"reason,omitempty" enum:"same_org,excluded,person_bound,prior_contact,classifier,fail_open"`
	AutomatedOutreachRule bool       `json:"automated_outreach_rule"`
	EvaluatedAt           *time.Time `json:"evaluated_at,omitempty"`
}

// Use the same expression in the index and the history lookup. A merged
// participant's current address cannot replace the immutable envelope.
func (s *Store) recipientHostSQL() string {
	if s.IsPostgreSQL() {
		return `LOWER(RTRIM(SPLIT_PART(TRIM(email_address), '@', -1), '.'))`
	}
	return `LOWER(RTRIM(SUBSTR(TRIM(email_address), INSTR(TRIM(email_address), '@')+1), '.'))`
}

func (s *Store) recipientHostIndex() string {
	return "ON message_recipients(" + s.recipientHostSQL() + ", message_id)"
}

type contactMessage struct {
	id, source, conversation int64
	sent                     nullableTimestamp
	email, owned, listed     bool
	kind, handle, host       string
}

func (s *Store) contactMessage(ctx context.Context, tx *loggedTx, id int64) (contactMessage, error) {
	m := contactMessage{id: id}
	var direct, thread, eligible bool
	var sender int64
	err := tx.QueryRowContext(ctx, `SELECT m.source_id, COALESCE(m.conversation_id,0), m.sent_at,
		COALESCE(m.message_type,''), m.list_id IS NOT NULL, COALESCE(m.sender_id,0), (`+s.senderNativeOwnershipSQL()+`),
		COALESCE((`+senderOneToOneChat+`),FALSE), COALESCE(c.conversation_type='email_thread',FALSE),
		(m.deleted_at IS NULL AND m.deleted_from_source_at IS NULL AND NOT `+s.activityUnsentSQL()+`
		 AND `+FullMessageWhere("m")+`), `+singleSenderAddress+`
		FROM messages m JOIN sources src ON src.id=m.source_id
		LEFT JOIN conversations c ON c.id=m.conversation_id WHERE m.id=?`, id).
		Scan(&m.source, &m.conversation, &m.sent, &m.kind, &m.listed, &sender, &m.owned, &direct, &thread, &eligible, &m.handle)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrMessageNotFound
	}
	if err != nil {
		return m, err
	}
	if !eligible || !m.sent.Valid || m.sent.Time.IsZero() {
		return m, ErrInvalidTriageFeedback
	}
	m.email = IsEmailMessageType(m.kind)
	if m.email {
		m.kind = "email"
		if !thread || deliveryMailbox(m.handle) == "" || m.handle != strings.ToLower(m.handle) {
			return m, ErrInvalidTriageFeedback
		}
		m.host, err = personfacts.NormalizeHostname(m.handle)
		return m, err
	}
	// Importing workspace IDs namespace handles, not the sender's home
	// organization. Never infer same_org from them (e.g. Slack Connect).
	if !direct || sender == 0 {
		return m, ErrInvalidTriageFeedback
	}
	err = tx.QueryRowContext(ctx, `SELECT CASE WHEN COUNT(*)=1 THEN MIN(i.identifier_value) ELSE '' END
		FROM participant_identifiers i WHERE i.participant_id=? AND i.identifier_type=? AND `+s.fullParticipantIdentifierWhere("i"), sender, m.kind).Scan(&m.handle)
	if err == nil && m.handle == "" && m.kind == "imessage" {
		err = tx.QueryRowContext(ctx, "SELECT COALESCE(phone_number,email_address,'') FROM participants WHERE id=?", sender).Scan(&m.handle)
	}
	return m, err
}

func ownHost(ctx context.Context, tx *loggedTx, host string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT address FROM account_identities WHERE address LIKE '%@%'`)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var address string
		if err := rows.Scan(&address); err != nil {
			return false, err
		}
		if own, err := personfacts.NormalizeHostname(address); err == nil && own == host {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (s *Store) unsolicitedSubject(ctx context.Context, tx *loggedTx, m contactMessage) (TriageFeedback, bool, error) {
	f, keys, err := s.triageSubject(ctx, tx, m.kind, m.handle)
	if err != nil {
		return f, false, err
	}
	if m.email {
		keys = append(keys, triageHandleKey("domain", m.host))
	}
	clause, args := messageExportInClause("subject_key", keys)
	var excluded bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM triage_feedback WHERE `+activeTriageExclusion+
		` AND `+clause+` AND category=?)`, append(args, TriageCategoryUnsolicited)...).Scan(&excluded)
	return f, excluded, err
}

func (s *Store) priorThreadOrDomain(ctx context.Context, tx *loggedTx, target contactMessage) (bool, error) {
	eligible := `m.id<>? AND (m.sent_at IS NULL OR m.sent_at<=?) AND m.deleted_at IS NULL
		AND m.deleted_from_source_at IS NULL AND NOT ` + s.activityUnsentSQL()
	var prior bool
	if !target.email {
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages m
			JOIN sources src ON src.id=m.source_id JOIN conversations c ON c.id=m.conversation_id
			WHERE m.source_id=? AND m.conversation_id=? AND (`+senderOneToOneChat+`)
			AND (`+s.senderNativeOwnershipSQL()+`) AND `+eligible+`)`,
			target.source, target.conversation, target.id, target.sent.Time.UTC()).Scan(&prior)
		return prior, err
	}

	// Bound candidate envelopes before inspecting message and ownership data.
	// Never interpret exhaustion, or a missing historical address, as new contact.
	var count int
	var incomplete bool
	err := tx.QueryRowContext(ctx, `WITH candidates AS MATERIALIZED (
		SELECT message_id, recipient_type FROM message_recipients
		WHERE `+s.recipientHostSQL()+`=? AND message_id<>? LIMIT ?
	), history AS (
		SELECT 1 FROM candidates mr JOIN messages m ON m.id=mr.message_id
		JOIN sources src ON src.id=m.source_id JOIN conversations c ON c.id=m.conversation_id
		WHERE c.conversation_type='email_thread' AND (
			(mr.recipient_type='from' AND m.conversation_id=?) OR
			(mr.recipient_type IN ('to','cc','bcc') AND (`+s.senderNativeOwnershipSQL()+`)))
		AND `+eligible+`
	)
	SELECT (SELECT COUNT(*) FROM candidates), EXISTS(SELECT 1 FROM history),
		EXISTS(SELECT 1 FROM messages m JOIN sources src ON src.id=m.source_id
			JOIN message_recipients mr ON mr.message_id=m.id
			WHERE m.conversation_id=? AND (mr.email_address IS NULL OR TRIM(mr.email_address)='')
			AND mr.recipient_type IN ('from','to','cc','bcc') AND `+eligible+`)`,
		target.host, target.id, maxSenderRelationshipMessages+1, target.conversation, target.id, target.sent.Time.UTC(),
		target.conversation, target.id, target.sent.Time.UTC()).Scan(&count, &prior, &incomplete)
	if err == nil && !prior && (count > maxSenderRelationshipMessages || incomplete) {
		return false, ErrSenderRelationshipLimit
	}
	return prior, err
}

// Only complete, plain-text discount ads qualify. Match the whole subject
// and body so an inquiry, a forwarded offer or an appended request for help
// cannot be classified on the strength of mailing headers or keywords.
var discountSubject = regexp.MustCompile(`(?i)^(limited[ -]time offer|flash sale|special offer|save [1-9][0-9]?%)( today)?[!.]?$`)
var discountBody = regexp.MustCompile(`(?i)^(save [1-9][0-9]?%|get [1-9][0-9]?% off)( (today|now|your (first|next) order))?[!.]? (shop now|buy now|claim your discount)[!.]?$`)

func completedCleanly(run *SyncRun, err error) bool {
	return err == nil && run.Status == SyncStatusCompleted && run.CompletedAt.Valid && run.ErrorsCount == 0 && run.ErrorMessage.String == ""
}

func (s *Store) automatedOutreach(ctx context.Context, m contactMessage) bool {
	// A webhook alone never establishes coverage. A failure after a good
	// poll also prevents classification, even when it was a webhook.
	if !completedCleanly(s.GetLatestSyncExcludingTypeContext(ctx, m.source, SyncTypeWebhook)) ||
		!completedCleanly(s.GetLatestSyncContext(ctx, m.source, 0)) {
		return false
	}
	raw, err := s.GetMessageRawContext(ctx, m.id)
	if err != nil {
		return false
	}
	msg, err := mime.Parse(raw)
	if err != nil || msg.Incomplete || len(msg.Errors) != 0 || msg.Date.IsZero() || len(msg.From) != 1 ||
		!strings.EqualFold(msg.From[0].Email, m.handle) || msg.BodyHTML != "" || len(msg.Attachments) != 0 ||
		msg.InReplyTo != "" || len(msg.References) != 0 {
		return false
	}
	signals := msg.AutomationSignals()
	return !signals.ListID && !signals.CalendarPart && signals.ListUnsubscribe && signals.PrecedenceBulk &&
		(len(msg.ReplyTo) == 0 && mime.IsNoReplyAddress(m.handle) || len(msg.ReplyTo) == 1 && signals.ReplyToNoReply) &&
		discountSubject.MatchString(strings.TrimSpace(msg.Subject)) && discountBody.MatchString(strings.Join(strings.Fields(msg.BodyText), " "))
}

func (s *Store) unsolicitedReason(ctx context.Context, tx *loggedTx, m contactMessage, rule bool) string {
	if m.email {
		same, err := ownHost(ctx, tx, m.host)
		if err != nil {
			return "fail_open"
		}
		if same {
			return "same_org"
		}
	}
	subject, excluded, err := s.unsolicitedSubject(ctx, tx, m)
	if err != nil {
		return "fail_open"
	}
	if excluded {
		return "excluded"
	}
	if subject.PersonUID != "" {
		return "person_bound"
	}
	if m.owned {
		return "prior_contact"
	}
	if m.email {
		evidence, err := s.SenderRelationshipsWithOptions(ctx, []string{m.handle}, SenderRelationshipOptions{
			ExcludeMessageID: m.id, SentThrough: m.sent.Time,
		})
		if err != nil {
			return "fail_open"
		}
		switch evidence[m.handle].Relationship {
		case "contact":
			return "person_bound"
		case "known":
			return "prior_contact"
		}
	}
	prior, err := s.priorThreadOrDomain(ctx, tx, m)
	if err != nil {
		return "fail_open"
	}
	if prior {
		return "prior_contact"
	}
	if rule && m.email && !m.listed && s.automatedOutreach(ctx, m) {
		return "classifier"
	}
	return "fail_open"
}

// EvaluateMessageUnsolicitedContext writes only the verdict. Read failures
// cannot leave a previous positive verdict in place. Cancellation aborts.
func (s *Store) EvaluateMessageUnsolicitedContext(ctx context.Context, id int64, rule bool) (*MessageUnsolicited, error) {
	result := &MessageUnsolicited{MessageID: id, Evaluated: true, Label: "not_unsolicited", Reason: "fail_open", AutomatedOutreachRule: rule}
	snapshot, release, err := s.BeginReadSnapshotContext(ctx)
	if err != nil {
		return nil, err
	}
	err = s.withReadSnapshotContext(snapshot, func(tx *loggedTx) error {
		m, err := s.contactMessage(snapshot, tx, id)
		if errors.Is(err, ErrMessageNotFound) {
			return err
		}
		if err == nil {
			result.Reason = s.unsolicitedReason(snapshot, tx, m, rule)
		}
		return nil
	})
	release()
	if err != nil {
		return nil, err
	}
	if result.Reason == "classifier" {
		result.Label = TriageCategoryUnsolicited
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	result.EvaluatedAt = &now
	err = s.withSourceMaintenanceGateContext(ctx, func(tx *loggedTx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO message_unsolicited(message_id,label,reason,automated_outreach_rule,evaluated_at)
			VALUES (?,?,?,?,?) ON CONFLICT(message_id) DO UPDATE SET label=excluded.label, reason=excluded.reason,
			automated_outreach_rule=excluded.automated_outreach_rule, evaluated_at=excluded.evaluated_at`,
			id, result.Label, result.Reason, rule, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// MessageUnsolicitedContext never evaluates or writes. Active exclusions
// mask a previous positive verdict for as long as the exclusion is active.
func (s *Store) MessageUnsolicitedContext(ctx context.Context, id int64) (*MessageUnsolicited, error) {
	result := &MessageUnsolicited{MessageID: id}
	err := s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		var at nullableTimestamp
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(u.label,''),COALESCE(u.reason,''),
			COALESCE(u.automated_outreach_rule,FALSE),u.evaluated_at FROM messages m
			LEFT JOIN message_unsolicited u ON u.message_id=m.id WHERE m.id=?`, id).
			Scan(&result.Label, &result.Reason, &result.AutomatedOutreachRule, &at)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrMessageNotFound
		}
		if err != nil || !at.Valid {
			return err
		}
		result.Evaluated, result.EvaluatedAt = true, &at.Time
		if result.Label == TriageCategoryUnsolicited {
			m, err := s.contactMessage(ctx, tx, id)
			if err != nil || !m.email {
				result.Label, result.Reason = "not_unsolicited", "fail_open"
				return nil
			}
			_, excluded, err := s.unsolicitedSubject(ctx, tx, m)
			if err != nil {
				result.Label, result.Reason = "not_unsolicited", "fail_open"
			} else if excluded {
				result.Label, result.Reason = "not_unsolicited", "excluded"
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
