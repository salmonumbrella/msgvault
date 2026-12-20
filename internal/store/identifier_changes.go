package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"go.kenn.io/msgvault/internal/emailattribution"
	"go.kenn.io/msgvault/internal/identifiers"
	"go.kenn.io/msgvault/internal/mailrecords"
	"go.kenn.io/msgvault/internal/verification"
)

func indexIdentifierBody(q querier, id int64, text, markup sql.NullString) error {
	if _, err := q.Exec("DELETE FROM identifier_claims WHERE message_id=? AND kind <> 'reply_to'", id); err != nil {
		return err
	}
	return putClaims(q, id, identifierBodyClaims(text, markup))
}

func identifierBodyClaims(text, markup sql.NullString) []identifiers.Claim {
	blocked, cue := verification.ClassifyFields(verification.Content{Text: text.String, HTML: markup.String})
	state := "clear"
	var claims []identifiers.Claim
	if blocked || text.String == verification.Masked {
		state = "blocked"
	} else {
		if cue {
			state = "cue"
		}
		claims = identifiers.Scan(text.String, markup.String)
	}
	return append(claims, identifiers.Claim{Kind: "visibility", Value: state})
}

func indexIdentifierRaw(q querier, id int64, raw []byte, format string) error {
	if _, err := q.Exec("DELETE FROM identifier_claims WHERE message_id=? AND kind = 'reply_to'", id); err != nil {
		return err
	}
	if format != "" && format != emailLinkageRawFormat {
		return nil
	}
	return putClaims(q, id, identifiers.ReplyTo(raw))
}

func putClaims(q querier, id int64, claims []identifiers.Claim) error {
	for _, claim := range claims {
		if _, err := q.Exec("INSERT INTO identifier_claims (message_id, kind, value) VALUES (?,?,?) ON CONFLICT DO NOTHING", id, claim.Kind, claim.Value); err != nil {
			return err
		}
	}
	return nil
}

// BackfillIdentifiersContext indexes one owner-requested page. The durable
// cursor advances only after all replacements in the page succeed.
func (s *Store) BackfillIdentifiersContext(ctx context.Context) (bool, error) {
	more := true
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		q := boundQuerier{ctx: ctx, q: tx}
		var cursor int64
		if err := q.QueryRow("SELECT value FROM archive_metadata WHERE key='identifier_cursor'").Scan(&cursor); err != nil {
			return err
		}
		if cursor < 0 {
			more = false
			return nil
		}
		for range 100 {
			var id int64
			err := q.QueryRow("SELECT id FROM messages WHERE id>? ORDER BY id LIMIT 1", cursor).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				cursor = -1
				more = false
				break
			}
			if err != nil {
				return err
			}
			if err := s.lockMeetingEvidenceWith(ctx, tx, id); err != nil {
				return err
			}
			var body, markup sql.NullString
			err = q.QueryRow("SELECT body_text,body_html FROM message_bodies WHERE message_id=?", id).Scan(&body, &markup)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err := indexIdentifierBody(q, id, body, markup); err != nil {
				return err
			}
			prefix, compression, err := s.messageRawHeaderPrefix(ctx, tx.callerTransaction(), id)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			// A damaged MIME header supplies no mailbox evidence. Continue indexing
			// later messages rather than blocking every subsequent page.
			var block []byte
			if len(prefix) > 0 {
				if header, decodeErr := decodeMessageRawHeaderBounded(prefix, compression, emailattribution.MaxHeaderBytes); decodeErr == nil {
					block = terminateHeaderBlock(header)
				}
			}
			if err := indexIdentifierRaw(q, id, block, emailLinkageRawFormat); err != nil {
				return err
			}
			cursor = id
		}
		_, err := q.Exec("UPDATE archive_metadata SET value=? WHERE key='identifier_cursor'", strconv.FormatInt(cursor, 10))
		return err
	})
	return more, err
}

const identifierSender = ` FROM messages m
 LEFT JOIN message_recipients mr ON mr.id = (SELECT r.id FROM message_recipients r WHERE r.message_id=m.id AND r.recipient_type='from' ORDER BY r.id LIMIT 1)
 JOIN participants p ON p.id=COALESCE(m.sender_id,mr.participant_id)
 LEFT JOIN person_participants pp ON pp.participant_id=p.id `

// matchingIdentifierAuthors resolves both direct senders and first From
// participants for messages imported without a sender_id.
func matchingIdentifierAuthors(predicate string) string {
	return `WITH authors AS (
 SELECT p.id FROM participants p LEFT JOIN person_participants pp ON pp.participant_id=p.id WHERE ` + predicate + `
 ), matching AS (
 SELECT id FROM messages WHERE sender_id IN (SELECT id FROM authors)
 UNION ALL
 SELECT r.message_id FROM message_recipients r JOIN messages m ON m.id=r.message_id
 WHERE r.recipient_type='from' AND m.sender_id IS NULL AND r.participant_id IN (SELECT id FROM authors)
 AND r.id=(SELECT MIN(f.id) FROM message_recipients f WHERE f.message_id=r.message_id AND f.recipient_type='from')
 )
`
}

const identifierIdentityColumns = `COALESCE(pp.person_id,0),p.id,m.source_id,LOWER(COALESCE(p.email_address,'')),COALESCE(p.phone_number,'')`
const incomingIdentifierMessage = `NOT COALESCE(m.is_from_me,FALSE) AND NOT m.draft_authored AND m.deleted_at IS NULL`

type identifierIdentity struct {
	person, participant, source int64
	email, phone                string
}

// The participant identifies the counterparty today. Only legacy rows
// without a From snapshot need its current address as a fallback.
var identifierFromSQL = `COALESCE(NULLIF(TRIM(mr.email_address), ''), ` + participantSenderEmailSQL + `)`

func (id identifierIdentity) predicate() (string, []any, string) {
	if id.person != 0 {
		return "p.id IN (SELECT participant_id FROM person_participants WHERE person_id=?)", []any{id.person}, fmt.Sprintf("person:%d", id.person)
	}
	if strings.Contains(id.email, "@") {
		return "pp.person_id IS NULL AND LOWER(p.email_address)=?", []any{id.email}, "email:" + id.email
	}
	if id.phone != "" {
		return "pp.person_id IS NULL AND p.phone_number=?", []any{id.phone}, "phone:" + id.phone
	}
	return "pp.person_id IS NULL AND p.id=?", []any{id.participant}, fmt.Sprintf("participant:%d:%d", id.source, id.participant)
}

// IdentifierHistoryContext resolves current attribution and visibility before
// comparing claims. The caller must have owner access.
func (s *Store) IdentifierHistoryContext(ctx context.Context, messageID, personID int64, kind string) (identifiers.History, error) {
	ctx, release, err := s.BeginReadSnapshotContext(ctx)
	if err != nil {
		return identifiers.History{}, err
	}
	defer release()
	reader := reboundSQLReader{SQLReader: ReadDBContext(ctx, s.db.DB), rebind: s.Rebind}
	return s.identifierHistory(ctx, reader, messageID, personID, kind)
}

func (s *Store) identifierHistory(ctx context.Context, r SQLReader, messageID, personID int64, kind string) (identifiers.History, error) {
	var empty identifiers.History
	who := identifierIdentity{person: personID}
	if messageID > 0 {
		err := r.QueryRowContext(ctx, "SELECT "+identifierIdentityColumns+identifierSender+"WHERE m.id=?", messageID).Scan(&who.person, &who.participant, &who.source, &who.email, &who.phone)
		if errors.Is(err, sql.ErrNoRows) {
			return empty, nil
		}
		if err != nil {
			return empty, err
		}
	} else if personID <= 0 {
		return empty, errors.New("message or person required")
	}
	return s.historyForIdentity(ctx, r, who, kind)
}

func (s *Store) historyForIdentity(ctx context.Context, r SQLReader, who identifierIdentity, kind string) (identifiers.History, error) {
	var empty identifiers.History
	predicate, args, key := who.predicate()
	// Drive both arms from indexed participant bindings. COALESCE on sender_id
	// alone would force a scan of the entire archive on every message detail.
	sourceFilter := ""
	if who.person == 0 && !strings.Contains(who.email, "@") && who.phone == "" {
		sourceFilter = " AND m.source_id=?"
		args = append(args, who.source)
	}
	rows, err := r.QueryContext(ctx, matchingIdentifierAuthors(predicate)+` SELECT m.id,COALESCE(m.sent_at,m.received_at,m.internal_date),m.message_type,`+identifierFromSQL+`,COALESCE(m.subject,''),COALESCE(m.snippet,''),COALESCE(c.title,''),COALESCE(CAST(m.metadata AS TEXT),''),
 COALESCE(ic.kind,''),COALESCE(ic.value,''),COALESCE(d.evidence,''),COALESCE(d.decision,''),COALESCE(a.filename,'')`+identifierSender+`
 JOIN matching ON matching.id=m.id
 JOIN conversations c ON c.id=m.conversation_id
 LEFT JOIN identifier_claims ic ON ic.message_id=m.id
 LEFT JOIN identifier_decisions d ON d.message_id=m.id
 LEFT JOIN attachments a ON a.message_id=m.id
 WHERE `+incomingIdentifierMessage+sourceFilter+`
 ORDER BY COALESCE(m.sent_at,m.received_at,m.internal_date) ASC NULLS FIRST,m.id,ic.kind,ic.value`, args...)
	if err != nil {
		return empty, err
	}
	defer func() { _ = rows.Close() }()
	var messages []identifierMessage
	decisions := map[string]string{}
	for rows.Next() {
		var row identifierMessage
		var claim identifiers.Claim
		var evidence, decision, filename string
		if err := rows.Scan(&row.id, &row.date, &row.channel, &row.sender, &row.content.Subject, &row.content.Snippet, &row.content.Title, &row.metadata, &claim.Kind, &claim.Value, &evidence, &decision, &filename); err != nil {
			return empty, err
		}
		if len(messages) == 0 || messages[len(messages)-1].id != row.id {
			messages = append(messages, row)
		}
		m := &messages[len(messages)-1]
		if evidence != "" {
			decisions[evidence] = decision
		}
		if filename != "" && !slices.Contains(m.content.Filenames, filename) {
			m.content.Filenames = append(m.content.Filenames, filename)
		}
		switch claim.Kind {
		case "visibility":
			m.visibility = claim.Value
		case "":
		default:
			if len(m.observed) == 0 || m.observed[len(m.observed)-1] != claim {
				m.observed = append(m.observed, claim)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return empty, err
	}
	var observations []identifiers.Observation
	for _, m := range messages {
		claims, err := m.claims(ctx, r, who.person != 0)
		if err != nil {
			return empty, err
		}
		for _, claim := range claims {
			if kind == "" || kind == claim.Kind {
				observations = append(observations, identifiers.Observation{MessageID: m.id, Date: m.date.Time, Claim: claim})
			}
		}
	}
	history := identifiers.Fold(key, observations, decisions)
	err = r.QueryRowContext(ctx, "SELECT value <> '-1' FROM archive_metadata WHERE key='identifier_cursor'").Scan(&history.Incomplete)
	return history, err
}

type identifierMessage struct {
	id                        int64
	date                      nullableTimestamp
	channel, sender, metadata string
	visibility                string
	observed                  []identifiers.Claim
	content                   verification.Content
}

func (m identifierMessage) claims(ctx context.Context, r SQLReader, linked bool) ([]identifiers.Claim, error) {
	if m.visibility == "blocked" {
		return nil, nil
	}
	var out []identifiers.Claim
	email := IsEmailMessageType(m.channel)
	explicit := false
	for _, claim := range m.observed {
		if claim.Kind == "reply_to" {
			if !email {
				continue
			}
			explicit = true
			out = append(out, identifiers.Claim{Kind: "reply_address", Value: claim.Value})
		}
		out = append(out, claim)
	}
	if email && strings.Contains(m.sender, "@") {
		if !explicit {
			out = append(out, identifiers.Claim{Kind: "reply_address", Value: strings.ToLower(m.sender)})
		}
		if linked {
			_, domain, _ := strings.Cut(m.sender, "@")
			if d := NormalizeDomain(domain); d != "" {
				out = append(out, identifiers.Claim{Kind: "domain", Value: d})
			}
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	// Imported fields are additional verification context, like filenames.
	for _, record := range mailrecords.ImportedFromMetadata(m.metadata) {
		for _, v := range record.Fields {
			m.content.Filenames = append(m.content.Filenames, v)
		}
	}
	blocked, cue := verification.ClassifyFields(m.content)
	if blocked {
		return nil, nil
	}
	if cue || m.visibility == "cue" || m.visibility == "" {
		err := r.QueryRowContext(ctx, "SELECT COALESCE(body_text,''),COALESCE(body_html,'') FROM message_bodies WHERE message_id=?", m.id).Scan(&m.content.Text, &m.content.HTML)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if m.content.Text == verification.Masked || verification.Is(m.content) {
			return nil, nil
		}
	}
	return out, nil
}

var ErrStaleIdentifierChange = errors.New("identifier change is no longer pending")

func (s *Store) ReviewIdentifierContext(ctx context.Context, id int64, evidence, decision string) error {
	if !slices.Contains([]string{"acknowledge", "dismiss"}, decision) {
		return errors.New("invalid identifier decision")
	}
	return s.withTxContext(ctx, func(tx *loggedTx) error {
		if err := s.lockMeetingEvidenceWith(ctx, tx, id); err != nil {
			return err
		}
		h, err := s.identifierHistory(ctx, reboundSQLReader{SQLReader: tx.callerTransaction(), rebind: s.Rebind}, id, 0, "")
		if err != nil {
			return err
		}
		for _, change := range h.Pending {
			if change.MessageID == id && change.Evidence == evidence {
				_, err := tx.ExecContext(ctx, "INSERT INTO identifier_decisions(message_id,evidence,decision) VALUES(?,?,?)", id, change.DecisionKey(), decision)
				return err
			}
		}
		return ErrStaleIdentifierChange
	})
}

// DraftIdentifierReviewContext returns a masked verdict bound to the exact
// resolved draft and the pending evidence. No approval is stored.
func (s *Store) DraftIdentifierReviewContext(ctx context.Context, d identifiers.DraftProbe) (identifiers.DraftReview, error) {
	var result identifiers.DraftReview
	ctx, release, err := s.BeginReadSnapshotContext(ctx)
	if err != nil {
		return result, err
	}
	defer release()
	reader := reboundSQLReader{SQLReader: ReadDBContext(ctx, s.db.DB), rebind: s.Rebind}
	if d.Current > 0 {
		err = reader.QueryRowContext(ctx, "SELECT COALESCE(reply_to_message_id,0) FROM messages WHERE id=?", d.Current).Scan(&d.Parent)
	} else if d.ChatReply != "" {
		err = reader.QueryRowContext(ctx, "SELECT id FROM messages WHERE conversation_id=? AND source_message_id=?", d.Conversation, d.ChatReply).Scan(&d.Parent)
	}
	if err != nil {
		return result, err
	}
	// Multiple aliases, recipients and claims can select the same person.
	// Resolve once per snapshot before reading any counterparty history.
	authors := map[string]identifierIdentity{}
	collect := func(query string, args ...any) error {
		rows, err := reader.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var who identifierIdentity
			if err := rows.Scan(&who.person, &who.participant, &who.source, &who.email, &who.phone); err != nil {
				return err
			}
			_, _, key := who.predicate()
			authors[key] = who
		}
		return rows.Err()
	}
	selectAuthors := "SELECT DISTINCT " + identifierIdentityColumns + identifierSender
	if d.Parent > 0 {
		if err := collect(selectAuthors+"WHERE m.id=? AND "+incomingIdentifierMessage, d.Parent); err != nil {
			return result, err
		}
	}
	candidates := map[identifiers.Claim]bool{}
	list, identified := d.Candidates()
	for _, c := range list {
		if candidates[c] {
			continue
		}
		candidates[c] = true
		if len(candidates) > 512 {
			return result, errors.New("too many draft identifiers")
		}
		query := selectAuthors + " JOIN identifier_claims ic ON ic.message_id=m.id WHERE ic.kind=? AND ic.value=? AND " + incomingIdentifierMessage
		args := []any{c.Kind, c.Value}
		switch c.Kind {
		case "reply_address":
			query = matchingIdentifierAuthors("LOWER(p.email_address)=?") + `
 , mailboxes AS (
 SELECT id FROM matching
 UNION ALL
 SELECT message_id FROM message_recipients WHERE recipient_type='from' AND LOWER(email_address)=?
 )
 ` + selectAuthors + `
 JOIN mailboxes ON mailboxes.id=m.id
 WHERE ` + incomingIdentifierMessage + ` AND LOWER(` + identifierFromSQL + `)=?`
			args = []any{c.Value, c.Value, c.Value}
		case "domain":
			// An exact mailbox or another claim selects the counterparty.
			// A shared host alone must never select unrelated people's histories.
			continue
		}
		if err := collect(query, args...); err != nil {
			return result, err
		}
	}
	if d.Parent > 0 || identified {
		if err := reader.QueryRowContext(ctx, "SELECT value <> '-1' FROM archive_metadata WHERE key='identifier_cursor'").Scan(&result.Incomplete); err != nil {
			return result, err
		}
	}
	var evidence []string
	for _, who := range authors {
		h, err := s.historyForIdentity(ctx, reader, who, "")
		if err != nil {
			return result, err
		}
		for _, c := range h.Pending {
			if c.MessageID == d.Parent || candidates[c.Claim] {
				evidence = append(evidence, c.Evidence)
			}
		}
	}
	slices.Sort(evidence)
	evidence = slices.Compact(evidence)
	result.Pending = len(evidence) > 0
	data, err := json.Marshal([]any{d, evidence, result.Incomplete})
	if err != nil {
		return result, err
	}
	result.Token = fmt.Sprintf("%x", sha256.Sum256(data))
	return result, nil
}
