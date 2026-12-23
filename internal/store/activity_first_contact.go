package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"go.kenn.io/msgvault/internal/calevent"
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

// earliestFirstContactTx reads the earliest linked event in the current snapshot.
func earliestFirstContactTx(ctx context.Context, tx *loggedTx, personID int64) (ActivityEvent, string, error) {
	eligible := ` FROM activity_event_persons aep JOIN activity_events ae ON ae.message_id = aep.message_id
 WHERE aep.person_id = ? AND aep.role <> 'member' AND ` + FullActivityEventWhere("aep")
	var event ActivityEvent
	var refKind, firstDate string
	err := tx.QueryRowContext(ctx, `SELECT aep.local_date`+eligible+` ORDER BY aep.local_date LIMIT 1`, personID).Scan(&firstDate)
	if err != nil {
		return event, refKind, err
	}
	date, err := time.Parse(time.DateOnly, firstDate)
	if err != nil {
		return event, refKind, fmt.Errorf("parse first appearance date: %w", err)
	}
	// UTC−12 through UTC+14 place the earliest timestamp within three local dates.
	endDate := date.AddDate(0, 0, 2).Format(time.DateOnly)
	err = tx.QueryRowContext(ctx, `SELECT ae.message_id, ae.occurred_at, ae.conversation_id, ae.ref_kind, ae.channel, ae.date_precision`+eligible+` AND aep.local_date BETWEEN ? AND ? ORDER BY ae.occurred_at, ae.message_id LIMIT 1`, personID, firstDate, endDate).Scan(&event.MessageID, &event.OccurredAt, &event.ConversationID, &refKind, &event.Channel, &event.DatePrecision)
	return event, refKind, err
}

// These sources do not archive independently dated reactions by actor.
const withoutDatedReactions = `'x_archive','telegram','telegram_sync','facebook_messenger','instagram_export',
 'facebook_comments','instagram_comments','instagram_mentions','facebook_messages','instagram_messages',
 'tiktok_export','linkedin_export','reddit','slack','slackdump','discord','beeper','google_chat','line','signal_export','imazing_csv'`

// Match actual participants before checking message eligibility. Roster membership
// alone says nothing about whether a person appeared in the archive.
func (s *Store) firstSeenGapsTx(ctx context.Context, tx *loggedTx, state *ContactState) error {
	status := "m.metadata ->> 'status'"
	if s.dialect.DriverName() != postgresDriverName {
		status = "CASE WHEN json_valid(m.metadata) THEN " + status + " END"
	}
	rows, err := tx.QueryContext(ctx, `WITH linked AS (SELECT participant_id FROM person_participants WHERE person_id = ?),
 appearances AS (
 SELECT message_id, TRUE AS reaction, created_at AS reacted_at FROM reactions WHERE removed_at IS NULL AND participant_id IN (SELECT participant_id FROM linked)
 UNION ALL SELECT id, FALSE, NULL FROM messages WHERE sender_id IN (SELECT participant_id FROM linked)
 UNION ALL SELECT message_id, FALSE, NULL FROM message_recipients WHERE participant_id IN (SELECT participant_id FROM linked)
 )
 SELECT src.source_type, MAX(CASE WHEN src.source_type IN (`+withoutDatedReactions+`) THEN 1 ELSE 0 END),
 MAX(CASE WHEN (a.reaction AND (a.reacted_at IS NULL OR a.reacted_at <= COALESCE(m.sent_at,m.received_at,m.internal_date)))
 OR COALESCE(NULLIF(m.sent_at, ?), NULLIF(m.received_at, ?), NULLIF(m.internal_date, ?)) IS NULL THEN 1 ELSE 0 END)
 FROM appearances a JOIN messages m ON m.id=a.message_id JOIN sources src ON src.id=m.source_id
 WHERE `+LiveMessagesWhere("m", true)+` AND `+FullMessageWhere("m")+` AND NOT `+s.activityUnsentSQL()+`
 AND NOT `+calevent.EmailInviteSQL("m.message_type", "src.source_type", "EXISTS (SELECT 1 FROM source_merge_archive_only_messages a WHERE a.message_id = m.id)")+`
 AND NOT (COALESCE(m.message_type,'')='calendar_event' AND LOWER(TRIM(COALESCE(`+status+`,'')))='cancelled')
 GROUP BY src.source_type ORDER BY src.source_type`, state.PersonID, time.Time{}, time.Time{}, time.Time{})
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var source string
		var unavailable, undated int
		if err := rows.Scan(&source, &unavailable, &undated); err != nil {
			return err
		}
		if unavailable != 0 {
			state.FirstSeenGaps = append(state.FirstSeenGaps, FirstSeenGap{SourceType: source, Kind: "dated_reactions_unavailable"})
		}
		if undated != 0 {
			state.FirstSeenGaps = append(state.FirstSeenGaps, FirstSeenGap{SourceType: source, Kind: "undated_events"})
		}
	}
	return rows.Err()
}

func (s *Store) populateFirstContactTx(ctx context.Context, tx *loggedTx, state *ContactState) error {
	if err := s.firstSeenGapsTx(ctx, tx, state); err != nil {
		return fmt.Errorf("read first appearance gaps: %w", err)
	}
	event, refKind, err := earliestFirstContactTx(ctx, tx, state.PersonID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read first contact: %w", err)
	}
	evidence := FirstSeenEvidence{Kind: refKind, DatePrecision: event.DatePrecision}
	// Some importers stamp reactions with the parent message time. Only
	// independently dated reactions can move first appearance earlier.
	var reactionID, actor int64
	var reactedAt time.Time
	err = tx.QueryRowContext(ctx, `SELECT r.message_id,r.participant_id,r.created_at FROM person_participants pp
 JOIN reactions r ON r.participant_id=pp.participant_id JOIN messages m ON m.id=r.message_id
 WHERE pp.person_id=? AND r.removed_at IS NULL AND r.created_at > COALESCE(m.sent_at,m.received_at,m.internal_date)
 AND `+LiveMessagesWhere("m", true)+` AND `+FullMessageWhere("m")+`
 AND NOT EXISTS (SELECT 1 FROM person_participants own WHERE own.person_id=? AND own.participant_id IN (`+OwnerParticipantIDsSQL()+`))
 ORDER BY r.created_at,r.id LIMIT 1`, state.PersonID, state.PersonID).Scan(&reactionID, &actor, &reactedAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read first reaction: %w", err)
	}
	if err == nil && (event.MessageID == 0 || reactedAt.Before(event.OccurredAt)) {
		event.MessageID, event.OccurredAt, refKind = reactionID, reactedAt, "message"
		evidence = FirstSeenEvidence{Kind: "reaction", ParticipantID: actor, DatePrecision: "timestamp"}
	}
	if event.MessageID == 0 {
		return nil
	}
	messageID := event.MessageID
	state.FirstSeenAt = utcNullTimePointer(sql.NullTime{Time: event.OccurredAt, Valid: true})
	state.FirstSeenRef = activityStoredRef(sql.NullString{String: refKind, Valid: true}, sql.NullInt64{Int64: messageID, Valid: true})
	candidates, err := s.loadActivityCandidatesByIDQueryerContext(ctx, tx, []int64{messageID})
	if err != nil {
		return fmt.Errorf("load first-contact candidate: %w", err)
	}
	candidate := candidates[0]
	evidence.SourceID, evidence.ConversationType = candidate.SourceID, candidate.ConversationType
	if err := tx.QueryRowContext(ctx, "SELECT source_type FROM sources WHERE id=?", candidate.SourceID).Scan(&evidence.SourceType); err != nil {
		return err
	}
	evidence.Direction, _ = activityDirection(candidate.SourceIsFromMe, candidate.Counterparts)
	state.FirstContactKind = FirstContactObserved
	if evidence.Kind == "reaction" {
		if evidence.Direction == DirectionOutbound {
			evidence.Direction = DirectionInbound
		} else {
			evidence.Direction = DirectionObserved
		}
		state.FirstSeenEvidence = &evidence
		return nil
	}
	for _, c := range candidate.Counterparts {
		if c.PersonID != nil && *c.PersonID == state.PersonID && c.RecipientType != "member" && (evidence.ParticipantID == 0 || c.ParticipantID < evidence.ParticipantID) {
			evidence.ParticipantID = c.ParticipantID
		}
	}
	if evidence.ParticipantID != 0 {
		state.FirstSeenEvidence = &evidence
	}
	if event.Channel != ChannelEmail {
		return nil
	}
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
