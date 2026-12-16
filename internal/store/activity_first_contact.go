package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const maxIntroCounterparts = 4

// FirstContactKind describes the evidence for a person's first appearance.
type FirstContactKind string

const (
	FirstContactEmailIntro FirstContactKind = "email_intro"
	FirstContactObserved   FirstContactKind = "observed"
)

// FirstContactIntroducer identifies the sender of an introduction email.
type FirstContactIntroducer struct {
	ParticipantID int64  `json:"participant_id"`
	DisplayName   string `json:"display_name"`
	PersonID      *int64 `json:"person_id,omitzero" nullable:"false"`
}

// ClassifyFirstContact describes a person's earliest linked event using current identities.
func ClassifyFirstContact(candidate ActivityCandidate, personID, envelopeSenderID int64) (FirstContactKind, *FirstContactIntroducer) {
	direction, _ := activityDirection(candidate.SourceIsFromMe, candidate.Counterparts)
	if IsMeetingMessageType(candidate.MessageType) || candidate.ConversationType != "email_thread" || direction != DirectionInbound || envelopeSenderID == 0 {
		return FirstContactObserved, nil
	}
	ownerLinked := activityOwnerLinked(candidate.Counterparts)
	var sender *ActivityCounterpart
	addressed := false
	others := map[audienceKey]struct{}{}
	for i := range candidate.Counterparts {
		c := &candidate.Counterparts[i]
		isTarget := c.PersonID != nil && *c.PersonID == personID
		if c.RecipientType == recipientTypeFrom {
			if envelopeSenderID == c.ParticipantID {
				sender = c
			}
			continue
		}
		if isTarget && (c.RecipientType == "to" || c.RecipientType == "cc") {
			addressed = true
		}
		if (c.RecipientType == "to" || c.RecipientType == "cc" || c.RecipientType == "bcc") && !isTarget && !ownerLinked(*c) {
			others[activityAudienceKey(*c)] = struct{}{}
		}
	}
	if sender != nil && !ownerLinked(*sender) && (sender.PersonID == nil || *sender.PersonID != personID) && addressed && len(others) <= maxIntroCounterparts {
		return FirstContactEmailIntro, &FirstContactIntroducer{ParticipantID: sender.ParticipantID, PersonID: sender.PersonID}
	}
	return FirstContactObserved, nil
}

// firstSeenVisibleSQL rechecks the shared message and conversation policy while projection catches up.
func (s *Store) firstSeenVisibleSQL() string {
	metadata := "m.metadata"
	if !s.IsPostgreSQL() {
		metadata = "(CASE WHEN json_valid(m.metadata) THEN m.metadata END)"
	}
	return `(` + LiveMessagesWhere("m", true) + `) AND ` + FullMessageWhere("m") + `
 AND COALESCE(m.is_sent, TRUE)
 AND (m.message_type <> 'calendar_event' OR LOWER(TRIM(COALESCE(` + metadata + ` ->> 'status', ''))) <> 'cancelled')`
}

// earliestFirstContactTx reads the earliest linked event in the current snapshot.
func (s *Store) earliestFirstContactTx(ctx context.Context, tx *loggedTx, personID int64) (ActivityEvent, FirstSeenEvidence, error) {
	eligible := ` FROM activity_event_persons aep
		JOIN activity_events ae ON ae.message_id = aep.message_id
		JOIN messages m ON m.id = aep.message_id
		JOIN conversations c ON c.id = m.conversation_id
		JOIN sources src ON src.id = ae.source_id
		WHERE aep.person_id = ? AND aep.role <> 'member' AND ` + s.firstSeenVisibleSQL() + `
		AND (src.source_type NOT IN ('tiktok_export', 'linkedin_export') OR EXISTS (
		 SELECT 1 FROM person_participants pp JOIN participant_identifiers pi ON pi.participant_id = pp.participant_id
		 WHERE pp.person_id = aep.person_id AND pi.identifier_type = 'linkedin'
         AND NOT EXISTS (SELECT 1 FROM participant_identifiers ambiguous WHERE ambiguous.participant_id = pp.participant_id AND ambiguous.identifier_type = 'linkedin_export_name')
		 AND src.source_type = 'linkedin_export'
		 AND ((aep.role IN ('sender', 'organizer') AND (EXISTS (SELECT 1 FROM message_recipients mr WHERE mr.message_id = m.id AND mr.recipient_type = 'from' AND mr.participant_id = pp.participant_id)
		   OR (m.sender_id = pp.participant_id AND NOT EXISTS (SELECT 1 FROM message_recipients mr WHERE mr.message_id = m.id AND mr.recipient_type = 'from'))))
		 OR (aep.role NOT IN ('sender', 'organizer') AND EXISTS (SELECT 1 FROM message_recipients mr WHERE mr.message_id = m.id AND mr.participant_id = pp.participant_id AND mr.recipient_type NOT IN ('from', 'member'))))
		))`
	var event ActivityEvent
	var evidence FirstSeenEvidence
	var firstDate string
	err := tx.QueryRowContext(ctx, `SELECT aep.local_date`+eligible+` ORDER BY aep.local_date LIMIT 1`, personID).Scan(&firstDate)
	if err != nil {
		return event, evidence, err
	}
	date, err := time.Parse(time.DateOnly, firstDate)
	if err != nil {
		return event, evidence, fmt.Errorf("parse first appearance date: %w", err)
	}
	// UTC−12 through UTC+14 place the earliest timestamp within three local dates.
	endDate := date.AddDate(0, 0, 2).Format(time.DateOnly)
	err = tx.QueryRowContext(ctx, `SELECT ae.message_id, ae.occurred_at, ae.ref_kind, ae.channel,
		ae.source_id, src.source_type, ae.direction, aep.role, ae.date_precision, ae.date_origin,
		CASE WHEN c.conversation_type = 'public_comments' THEN 'public_comment'
		     WHEN c.conversation_type = 'direct_chat' AND ae.channel = 'chat' THEN 'direct_message'
		     ELSE ae.ref_kind END`+eligible+`
		AND aep.local_date BETWEEN ? AND ? ORDER BY ae.occurred_at, ae.message_id LIMIT 1`,
		personID, firstDate, endDate).Scan(&event.MessageID, &event.OccurredAt, &event.RefKind, &event.Channel,
		&evidence.SourceID, &evidence.SourceType, &evidence.Direction, &evidence.Role,
		&evidence.DatePrecision, &evidence.DateOrigin, &evidence.Kind)
	return event, evidence, err
}

// Match the projected role, including the projector's sender fallback when
// there is no From envelope. A participant with multiple identifier types
// does not tell us which one supplied the binding.
func firstSeenMatchTx(ctx context.Context, tx *loggedTx, personID, messageID int64, evidence *FirstSeenEvidence) error {
	sender := evidence.Role == RoleSender || evidence.Role == RoleOrganizer
	err := tx.QueryRowContext(ctx, `
		WITH envelope AS (
			SELECT participant_id, recipient_type FROM message_recipients WHERE message_id = ?
		), matches AS (
			SELECT participant_id FROM envelope
			WHERE (recipient_type = 'from') = ? AND recipient_type <> 'member'
			UNION ALL
			SELECT sender_id FROM messages WHERE id = ? AND ?
			  AND NOT EXISTS (SELECT 1 FROM envelope WHERE recipient_type = 'from')
		)
		SELECT pp.participant_id,
		       CASE WHEN MIN(pi.identifier_type) = MAX(pi.identifier_type) THEN MIN(pi.identifier_type) ELSE '' END
		FROM matches mr
		JOIN person_participants pp ON pp.participant_id = mr.participant_id
		LEFT JOIN participant_identifiers pi ON pi.participant_id = pp.participant_id
		WHERE pp.person_id = ? AND (? <> 'linkedin_export' OR (
		 EXISTS (SELECT 1 FROM participant_identifiers trusted WHERE trusted.participant_id = pp.participant_id AND trusted.identifier_type = 'linkedin')
		 AND NOT EXISTS (SELECT 1 FROM participant_identifiers ambiguous WHERE ambiguous.participant_id = pp.participant_id AND ambiguous.identifier_type = 'linkedin_export_name')))
		GROUP BY pp.participant_id ORDER BY pp.participant_id LIMIT 1`,
		messageID, sender, messageID, sender, personID, evidence.SourceType).Scan(&evidence.MatchedParticipantID, &evidence.MatchedIdentifierType)
	if errors.Is(err, sql.ErrNoRows) {
		// A stale projection may no longer have a matching binding.
		return nil
	}
	return err
}

func (s *Store) populateFirstContactTx(ctx context.Context, tx *loggedTx, state *ContactState) error {
	coverage, err := s.firstSeenCoverageTx(ctx, tx, state.PersonID)
	if err != nil {
		return fmt.Errorf("read first appearance coverage: %w", err)
	}
	state.FirstSeenCoverage = coverage
	event, evidence, err := s.earliestFirstContactTx(ctx, tx, state.PersonID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read first contact: %w", err)
	}
	messageID := event.MessageID
	if err := firstSeenMatchTx(ctx, tx, state.PersonID, messageID, &evidence); err != nil {
		return fmt.Errorf("read first appearance binding: %w", err)
	}
	state.FirstSeenEvidence = &evidence
	state.FirstSeenAt = timePointerUTC(event.OccurredAt)
	state.FirstSeenRef = activityStoredRef(sql.NullString{String: string(event.RefKind), Valid: true}, sql.NullInt64{Int64: messageID, Valid: true})
	if event.Channel != ChannelEmail {
		state.FirstContactKind = FirstContactObserved
		return nil
	}
	candidates, err := s.loadActivityCandidatesByIDQueryerContext(ctx, tx, []int64{messageID})
	if err != nil {
		return fmt.Errorf("load first-contact candidate: %w", err)
	}
	candidate := candidates[0]
	var count, participants, relayed int
	var senderID, recordedSenderID sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT COUNT(DISTINCT NULLIF(LOWER(TRIM(mr.email_address)), '')),
 COUNT(DISTINCT CASE WHEN NULLIF(TRIM(mr.email_address), '') IS NOT NULL THEN mr.participant_id END),
 MIN(CASE WHEN NULLIF(TRIM(mr.email_address), '') IS NOT NULL THEN mr.participant_id END), m.sender_id,
 SUM(CASE WHEN mr.is_relayed THEN 1 ELSE 0 END)
 FROM messages m LEFT JOIN message_recipients mr ON mr.message_id = m.id AND mr.recipient_type = 'from'
 WHERE m.id = ? GROUP BY m.sender_id`, messageID).Scan(&count, &participants, &senderID, &recordedSenderID, &relayed)
	if err != nil {
		return fmt.Errorf("load first-contact sender evidence: %w", err)
	}
	if count != 1 || participants != 1 || relayed != 0 || (recordedSenderID.Valid && recordedSenderID.Int64 != senderID.Int64) {
		senderID = sql.NullInt64{}
	}
	state.FirstContactKind, state.Introducer = ClassifyFirstContact(candidate, state.PersonID, senderID.Int64)
	if state.Introducer != nil {
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(TRIM(person.display_name), ''), NULLIF(TRIM(`+participantSenderNameSQL+`), ''), NULLIF(TRIM(p.email_address), ''), NULLIF(TRIM(p.phone_number), ''), '') FROM participants p
  LEFT JOIN persons person ON person.id = ?
  LEFT JOIN message_recipients mr ON mr.participant_id = p.id AND mr.message_id = ? AND mr.recipient_type = 'from'
  WHERE p.id = ? ORDER BY mr.id LIMIT 1`, state.Introducer.PersonID, messageID, state.Introducer.ParticipantID).Scan(&state.Introducer.DisplayName)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("load first-contact introducer: %w", err)
		}
	}
	return nil
}

// Coverage examines only indexed message edges of the bound participants.
func (s *Store) firstSeenCoverageQuery(personID int64) (string, []any) {
	return `SELECT src.source_type,
   MAX(CASE WHEN (m.sent_at IS NULL OR m.sent_at = ?) AND (m.received_at IS NULL OR m.received_at = ?)
     AND (m.internal_date IS NULL OR m.internal_date = ?) THEN 1 ELSE 0 END),
   MAX(CASE WHEN EXISTS (SELECT 1 FROM person_participants pp
     JOIN participant_identifiers pi ON pi.participant_id = pp.participant_id
     WHERE pp.person_id = ? AND ((src.source_type = 'tiktok_export' AND pi.identifier_type = 'tiktok_export')
        OR (src.source_type = 'linkedin_export' AND pi.identifier_type = 'linkedin_export_name'))
       AND (m.sender_id = pp.participant_id OR EXISTS (SELECT 1 FROM message_recipients mr
         WHERE mr.message_id = m.id AND mr.participant_id = pp.participant_id AND mr.recipient_type <> 'member')))
     THEN 1 ELSE 0 END)
 FROM messages m JOIN sources src ON src.id = m.source_id
 WHERE m.id IN (
   SELECT id FROM messages WHERE sender_id IN (SELECT participant_id FROM person_participants WHERE person_id = ?)
   UNION
   SELECT message_id FROM message_recipients WHERE participant_id IN (SELECT participant_id FROM person_participants WHERE person_id = ?) AND recipient_type <> 'member'
 ) AND ` + s.firstSeenVisibleSQL() + `
 GROUP BY src.source_type ORDER BY src.source_type`, []any{time.Time{}, time.Time{}, time.Time{}, personID, personID, personID}
}

func (s *Store) firstSeenCoverageTx(ctx context.Context, tx *loggedTx, personID int64) (*FirstSeenCoverage, error) {
	query, args := s.firstSeenCoverageQuery(personID)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	coverage := &FirstSeenCoverage{Gaps: []FirstSeenCoverageGap{}}
	for rows.Next() {
		var source string
		var undated, ambiguous int
		if err := rows.Scan(&source, &undated, &ambiguous); err != nil {
			return nil, err
		}
		switch source {
		case "x_archive", "facebook_comments", "instagram_comments", "instagram_mentions", "instagram_export":
			coverage.Gaps = append(coverage.Gaps, FirstSeenCoverageGap{Kind: "likes_not_archived", SourceType: source})
		}
		if ambiguous != 0 {
			coverage.Gaps = append(coverage.Gaps, FirstSeenCoverageGap{Kind: "ambiguous_actor", SourceType: source})
		}
		if source == "tiktok_export" {
			coverage.Gaps = append(coverage.Gaps, FirstSeenCoverageGap{Kind: "timestamp_timezone_unknown", SourceType: source})
		}
		if undated != 0 {
			coverage.Gaps = append(coverage.Gaps, FirstSeenCoverageGap{Kind: "undated_events", SourceType: source})
		}
	}
	return coverage, rows.Err()
}
