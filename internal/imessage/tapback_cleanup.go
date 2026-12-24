package imessage

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"go.kenn.io/msgvault/internal/store"
)

// TapbackCleanup reports only visible standalone messages found in chat.db.
type TapbackCleanup struct {
	UpdatedTargets int
	Unverified     bool
	Outcomes       map[int64]string
	MessageIDs     []int64
}

type tapbackCleanup struct {
	TapbackCleanup

	preview  bool
	writes   []tapbackWrite
	archived map[int64]store.StoredMessage
	actors   map[int64]string
	senders  map[int64]int64
}

// CleanTapbacks replays complete histories without advancing import state.
// The caller may hide the returned archive IDs only after a successful apply.
func (c *Client) CleanTapbacks(ctx context.Context, s *store.Store, sourceID int64, preview bool) (TapbackCleanup, error) {
	plan := &tapbackCleanup{
		preview:  preview,
		archived: map[int64]store.StoredMessage{},
		actors:   map[int64]string{},
		senders:  map[int64]int64{},
	}
	plan.Outcomes = map[int64]string{}
	if err := c.prepareMessageColumns(ctx); err != nil {
		return TapbackCleanup{}, err
	}
	if !c.hasTapbackColumns() {
		return TapbackCleanup{}, errors.New("chat.db lacks required associated_message_type or associated_message_guid columns")
	}
	check, err := c.verifyCursorAnchors(ctx, s, sourceID)
	if err != nil {
		return TapbackCleanup{}, err
	}
	groups := map[string][]messageRow{}
	var after int64
	for {
		events, err := c.fetchTapbackPage(ctx, after)
		if err != nil {
			return TapbackCleanup{}, err
		}
		if len(events) == 0 {
			break
		}
		after = events[len(events)-1].ROWID
		keys := make([]string, len(events))
		for i, msg := range events {
			keys[i] = strconv.FormatInt(msg.ROWID, 10)
		}
		stored, err := s.TapbackMessagesContext(ctx, sourceID, rawFormatIMessage, keys)
		if err != nil {
			return TapbackCleanup{}, err
		}
		for i, msg := range events {
			target := tapbackTarget(msg.AssocGUID)
			groups[target] = append(groups[target], compactTapback(msg))
			item, ok := stored[keys[i]]
			if !ok {
				continue
			}
			matched, err := checkArchivedMessageGUID(msg.ROWID, msg.GUID, item.Raw)
			if err != nil {
				return TapbackCleanup{}, err
			}
			if !matched {
				plan.Outcomes[msg.ROWID] = "missing event GUID"
				continue
			}
			item.Raw = nil
			plan.archived[msg.ROWID] = item
			plan.Outcomes[msg.ROWID] = "missing, ambiguous or hidden target"
		}
	}
	if !check.cursorMatched && len(plan.Outcomes) == 0 {
		return TapbackCleanup{Unverified: true}, nil
	}
	delete(groups, "")
	for target, events := range groups {
		if !slices.ContainsFunc(events, func(msg messageRow) bool { return plan.archived[msg.ROWID].ID != 0 }) {
			delete(groups, target)
		}
	}
	if err := c.resolveCleanupSenders(ctx, s, groups, plan); err != nil {
		return TapbackCleanup{}, err
	}
	if err := c.flushTapbacks(ctx, s, sourceID, groups, 0, nil, nil, &ImportSummary{}, plan); err != nil {
		return TapbackCleanup{}, err
	}
	// Every candidate and target GUID must pass before the first reaction write.
	for _, write := range plan.writes {
		if err := write.save(ctx, s); err != nil {
			return TapbackCleanup{UpdatedTargets: plan.UpdatedTargets}, fmt.Errorf("apply tapbacks to message %d: %w", write.messageID, err)
		}
		plan.UpdatedTargets++
	}
	return plan.TapbackCleanup, nil
}

func (c *Client) resolveCleanupSenders(ctx context.Context, s *store.Store, groups map[string][]messageRow, plan *tapbackCleanup) error {
	var err error
	participants := map[string]int64{}
	for _, events := range groups {
		for _, msg := range events {
			var handle, actor string
			if msg.IsFromMe != 0 {
				handle = cmp.Or(c.ownerHandle, defaultOwnerEmail)
			} else if msg.HandleID != nil {
				handle = *msg.HandleID
				actor = tapbackActor(handle)
			} else {
				continue
			}
			pid, ok := participants[handle]
			if !ok {
				phone, email, _ := resolveHandle(handle)
				pid, err = lookupParticipant(ctx, s, phone, email)
				if err != nil {
					return err
				}
				participants[handle] = pid
			}
			plan.actors[msg.ROWID], plan.senders[msg.ROWID] = actor, pid
		}
	}
	return nil
}

// Cleanup needs event history across all dates, independent of import filters
// and chat membership. Each event appears once even in multiple chats.
func (c *Client) fetchTapbackPage(ctx context.Context, after int64) ([]messageRow, error) {
	emoji := optionalColumn(c.messageColumns, "m", "associated_message_emoji", "NULL")
	rows, err := c.db.QueryContext(ctx, `
		SELECT m.ROWID, m.guid, m.date, m.is_from_me, h.id,
		       m.associated_message_type, m.associated_message_guid, `+emoji+`
		FROM message m LEFT JOIN handle h ON h.ROWID = m.handle_id
		WHERE m.ROWID > ? AND `+tapbackPredicate+`
		ORDER BY m.ROWID LIMIT ?`, after, c.pageSize)
	if err != nil {
		return nil, fmt.Errorf("query tapbacks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var events []messageRow
	for rows.Next() {
		var msg messageRow
		if err := rows.Scan(&msg.ROWID, &msg.GUID, &msg.Date, &msg.IsFromMe, &msg.HandleID,
			&msg.AssocType, &msg.AssocGUID, &msg.AssocEmoji); err != nil {
			return nil, fmt.Errorf("scan tapback: %w", err)
		}
		events = append(events, msg)
	}
	return events, rows.Err()
}

func (p *tapbackCleanup) resolve(msg messageRow) (string, int64, error) {
	return p.actors[msg.ROWID], p.senders[msg.ROWID], nil
}

// Only replay senders with a visible, verified standalone message. Without --me, keep the recorded owner.
func (p *tapbackCleanup) candidates(events []messageRow, ownerHandle, recorded string) ([]messageRow, map[int64]string) {
	invalid := map[int64]string{}
	selected := map[int64]bool{}
	for _, msg := range events {
		pid := p.senders[msg.ROWID]
		item, ok := p.archived[msg.ROWID]
		if !ok {
			continue
		}
		if item.HasAttachments {
			p.Outcomes[msg.ROWID] = "has attachment"
			continue
		}
		matches := item.SenderID.Valid && item.SenderID.Int64 == pid && (msg.IsFromMe == 0 || cmp.Or(recorded, tapbackActor(defaultOwnerEmail)) == tapbackActor(defaultOwnerEmail))
		if msg.IsFromMe != 0 && ownerHandle != "" {
			matches = item.SourceIsFromMe.Valid && item.SourceIsFromMe.Bool
		}
		if pid == 0 || !matches {
			p.Outcomes[msg.ROWID] = "sender mismatch"
			invalid[pid] = "sender mismatch"
			invalid[item.SenderID.Int64] = "sender mismatch"
			continue
		}
		selected[pid] = true
	}
	return slices.DeleteFunc(events, func(msg messageRow) bool { return !selected[p.senders[msg.ROWID]] }), invalid
}

func (p *tapbackCleanup) record(events []messageRow, invalid map[int64]string, last map[int64]appliedTapback) {
	for _, msg := range events {
		item, ok := p.archived[msg.ROWID]
		if !ok || item.HasAttachments {
			continue
		}
		pid := p.senders[msg.ROWID]
		if reason := invalid[pid]; reason != "" {
			p.Outcomes[msg.ROWID] = reason
			continue
		}
		outcome := "superseded"
		if *msg.AssocType >= 3000 {
			outcome = "matching removal"
		} else if last[pid].GUID == tapbackHash(msg.GUID) {
			outcome = "final reaction"
		}
		p.Outcomes[msg.ROWID] = outcome
		p.MessageIDs = append(p.MessageIDs, item.ID)
	}
}
