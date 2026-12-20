package beeper

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textutil"
)

const pendingContextFormat = "beeper_json_pending"

var (
	errContextIdentity = errors.New("Beeper context unavailable: cannot verify archived and live identities")
	errContextWindow   = errors.New("Beeper cannot reliably center a window around this message")
	errContextPartial  = errors.New("Beeper context refresh incomplete, some messages may have been saved")
)

type ContextReport struct {
	CheckedAt     time.Time        `json:"checked_at"`
	AnchorChanged bool             `json:"anchor_changed"`
	BeforeGap     string           `json:"before_gap"`
	AfterGap      string           `json:"after_gap"`
	Messages      []ContextMessage `json:"messages"`
}

type ContextMessage struct {
	ID              int64     `json:"id"`
	Timestamp       time.Time `json:"timestamp"`
	Position        string    `json:"position"`
	Snippet         string    `json:"snippet"`
	Deleted         bool      `json:"deleted"`
	RepliesToAnchor bool      `json:"replies_to_anchor"`
	MissingParent   bool      `json:"missing_parent"`
}

// RefreshContext owns the source without starting a sync run. Even completing
// a run with an empty cursor would supersede an interrupted sync's checkpoint.
func (imp *Importer) RefreshContext(ctx context.Context, id int64, included func(string) bool) (_ *ContextReport, err error) {
	s := imp.store
	sourceID, chat, err := s.MessageArchiveChatContext(ctx, id)
	if err != nil || strings.HasPrefix(chat, "msgvault-archive:") {
		return nil, errContextIdentity
	}
	source, err := s.GetSourceByIDContext(ctx, sourceID)
	if err != nil || source.SourceType != sourceTypeBeeper || source.HistoryOnly || source.MergedIntoSourceID != 0 ||
		included == nil || !included(source.Identifier) {
		return nil, errContextIdentity
	}
	lock, err := s.AcquireSyncExecutionContext(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil && ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
			err = errors.Join(ctx.Err(), err)
		}
		err = errors.Join(err, lock.Release())
	}()
	if err = lock.RejectConflictingOperation(ctx); err != nil {
		return nil, err
	}
	sid, c, err := s.MessageArchiveChatContext(ctx, id)
	if err != nil || sid != sourceID || c != chat {
		return nil, errContextIdentity
	}
	src, err := s.GetSourceByIDContext(ctx, sid)
	if err != nil || src.SourceType != sourceTypeBeeper || src.Identifier != source.Identifier || src.HistoryOnly || src.MergedIntoSourceID != 0 {
		return nil, errContextIdentity
	}
	_, marked, err := s.GetArchiveMarker(ctx, store.BeeperReanchorMarkerKey(sid))
	if err != nil || marked {
		return nil, errContextIdentity
	}
	retired, err := s.HasInvalidatedBeeperMessages(ctx, sid)
	if err != nil || retired {
		return nil, errContextIdentity
	}
	anyRetired, err := s.HasAnyInvalidatedBeeperMessages(ctx, sid)
	if err != nil {
		return nil, err
	}
	key, err := s.GetMessageSourceID(ctx, id)
	if err != nil || strings.HasPrefix(key, "msgvault-invalidated:") || strings.HasPrefix(key, "msgvault-archive:") {
		return nil, errContextIdentity
	}
	for _, part := range []string{src.Identifier, chat, key} {
		if strings.TrimSpace(part) == "" || part == "." || part == ".." {
			return nil, errContextIdentity
		}
	}
	cs, err := imp.contextProgress(ctx, sid, chat)
	if err != nil {
		return nil, err
	}
	// Bound this operation without changing the shared sync client.
	client := *imp.client
	client.maxJSONBytes = 8 << 20
	transport := *client.http
	transport.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.http = &transport
	account, err := client.GetAccount(ctx, src.Identifier)
	if err != nil || accountRouteProofFailure(account, src.Identifier) != "" {
		return nil, errContextIdentity
	}
	room, err := client.GetChat(ctx, chat)
	if err != nil || room.ID != chat || room.AccountID != src.Identifier || room.Merge != nil || room.MergedIntoChatID != "" {
		return nil, errContextIdentity
	}
	anchor, err := client.GetMessage(ctx, chat, key)
	if err != nil || anchor.ID != key || anchor.AccountID != src.Identifier || anchor.ChatID != chat || anchor.Type == "REACTION" || anchor.IsHidden && !anchor.IsDeleted {
		return nil, errContextIdentity
	}
	window, err := client.contextWindow(ctx, anchor)
	if err != nil {
		return nil, err
	}
	// A resumed backfill may flush a checkpointed reply without
	// revisiting its child. Do not apply a change it would overwrite.
	if len(cs.PendingReplies) > 0 {
		buffered := make(map[string]string)
		for _, pair := range cs.PendingReplies {
			buffered[pair[0]] = pair[1] // last pair wins in flushReplies
		}
		for i := range window.messages {
			m := &window.messages[i]
			if parent, ok := buffered[m.ID]; ok && parent != m.LinkedMessageID {
				return nil, errors.New("Beeper reply changed during an interrupted sync. Resume the account sync before refreshing context")
			}
		}
		cs.PendingReplies = nil
	}
	scoped := NewImporter(s, imp.client)
	scoped.res = newParticipantResolver(s, src.Identifier)
	cc := &chatScope{sourceID: sid, chatID: chat, cs: cs, opts: ImportOptions{
		AccountID: src.Identifier, NoMedia: true, hasAnyInvalidatedMessages: anyRetired,
	}}
	return scoped.saveContext(ctx, cc, id, anchor, window)
}

func (imp *Importer) contextProgress(ctx context.Context, sid int64, chat string) (*ChatState, error) {
	prev, err := imp.store.GetLastSuccessfulSyncContext(ctx, sid)
	if err != nil && !errors.Is(err, store.ErrSyncRunNotFound) {
		return nil, err
	}
	cp, err := imp.store.GetLatestCheckpointedSyncContext(ctx, sid)
	if err != nil && !errors.Is(err, store.ErrSyncRunNotFound) {
		return nil, err
	}
	state, err := resumeState(prev, cp, false)
	if err != nil {
		return nil, errors.New("cannot read Beeper sync progress")
	}
	cs := state.EnsureChat(chat)
	if cs == nil || cs.Merged {
		return nil, errContextIdentity
	}
	if cs.ReconcileAfter != "" && parseReconcileAfter(cs.ReconcileAfter).IsZero() {
		return nil, errors.New("invalid Beeper history boundary")
	}
	return cs, nil
}

type contextWindow struct {
	messages              []Message
	moreBefore, moreAfter bool
}

func contextGap(more bool) string {
	if more {
		return "Beeper reports more messages beyond this window (unconfirmed)"
	}
	return "coverage beyond this window is unknown"
}

// Pages are newest first. Sort keys are opaque, so prove adjacency by
// walking back across each boundary instead of comparing cursor values.
func (client *Client) contextWindow(ctx context.Context, a *Message) (*contextWindow, error) {
	// The forward pages share one result set with the anchor. Reverse
	// probes independently revisit messages in that set.
	validator := func() func(*Message) bool {
		ids, keys := map[string]bool{}, map[string]bool{}
		return func(m *Message) bool {
			if ids[m.ID] || keys[m.SortKey] {
				return false
			}
			ids[m.ID], keys[m.SortKey] = true, true
			return m.AccountID == a.AccountID && m.ChatID == a.ChatID && strings.TrimSpace(m.ID) != "" && strings.TrimSpace(m.SortKey) != "" &&
				!m.Timestamp.IsZero() && !strings.HasPrefix(m.ID, "msgvault-invalidated:") && !strings.HasPrefix(m.ID, "msgvault-archive:")
		}
	}
	valid := validator()
	if !valid(a) {
		return nil, errContextWindow
	}
	page := func(cursor, dir string, accept func(*Message) bool) (*ListMessagesOutput, error) {
		p, err := client.ListMessagesPage(ctx, a.ChatID, cursor, dir)
		if err != nil || len(p.Items) > 100 {
			return nil, errContextWindow
		}
		for i := range p.Items {
			m := &p.Items[i]
			if !accept(m) || m.SortKey == cursor {
				return nil, errContextWindow
			}
		}
		return p, nil
	}
	older, err := page(a.SortKey, "before", valid)
	if err != nil {
		return nil, err
	}
	newer, err := page(a.SortKey, "after", valid)
	if err != nil {
		return nil, err
	}
	before, after := older.Items, newer.Items
	window := slices.Concat(after, []Message{*a}, before)
	for i := 1; i < len(window); i++ {
		if window[i].Timestamp.After(window[i-1].Timestamp) {
			return nil, errContextWindow
		}
	}
	verify := func(cursor, dir string) bool {
		reverse, err := page(cursor, dir, validator())
		if err != nil || len(reverse.Items) == 0 {
			return false
		}
		back := reverse.Items
		if dir == "after" {
			slices.Reverse(back)
		}
		if dir == "" && len(back) != 1 {
			return false
		}
		if !sameJSON(back[0].Raw, a.Raw) {
			return false
		}
		// The reverse page may also expose the opposite side. Reject
		// conflicting evidence, including a falsely empty original page.
		for i := 1; i < len(back); i++ {
			idx := i - 1
			if dir == "after" {
				idx = len(after) - i
				if idx < 0 || !sameJSON(back[i].Raw, after[idx].Raw) {
					return false
				}
			} else if idx >= len(before) || !sameJSON(back[i].Raw, before[idx].Raw) {
				return false
			}
		}
		return true
	}
	if len(before) > 0 && !verify(before[0].SortKey, "after") ||
		len(after) > 0 && !verify(after[len(after)-1].SortKey, "before") ||
		len(window) == 1 && !verify("", "") {
		return nil, errContextWindow
	}
	slices.Reverse(window)
	return &contextWindow{messages: window, moreBefore: older.HasMore, moreAfter: newer.HasMore}, nil
}

func (imp *Importer) contextIdentity(ctx context.Context, prior store.StoredMessage, m *Message, anchor bool) bool {
	if len(prior.Raw) == 0 {
		// A first insertion can stop between writing metadata and writing raw.
		// Only resume a neighbor whose durable sender binding still agrees.
		if anchor || !prior.SentAt.Valid || prior.SentAt.Time.Sub(m.Timestamp).Abs() >= time.Microsecond || !prior.SourceIsFromMe.Valid || prior.SourceIsFromMe.Bool != m.IsSender {
			return false
		}
		if _, err := imp.store.GetMessageRawContext(ctx, prior.ID); !errors.Is(err, sql.ErrNoRows) {
			return false
		}
		pid, _, err := imp.store.ParticipantByIdentifierContext(ctx, participantIdentifierType, imp.res.identifierForUser(m.SenderID))
		return err == nil && pid != 0 && prior.SenderID.Valid && prior.SenderID.Int64 == pid
	}
	var old Message
	return json.Unmarshal(prior.Raw, &old) == nil && old.ID == m.ID && old.ChatID == m.ChatID &&
		old.AccountID == m.AccountID && old.SenderID == m.SenderID && old.IsSender == m.IsSender && old.Timestamp.Equal(m.Timestamp)
}

func (imp *Importer) saveContext(ctx context.Context, cc *chatScope, id int64, a *Message, pages *contextWindow) (*ContextReport, error) {
	window := pages.messages
	ids := pageMessageIDs(window)
	for i := range window {
		if parent := window[i].LinkedMessageID; parent != "" {
			ids = append(ids, parent)
		}
	}
	rows, err := imp.store.StoredMessagesContext(ctx, cc.sourceID, rawArchiveFormat, ids)
	if err != nil {
		return nil, err
	}
	if rows[a.ID].ID != id {
		return nil, errContextIdentity
	}
	cc.convID = rows[a.ID].ConversationID
	existing := make(map[string]int64, len(rows))
	for key, row := range rows {
		if row.ConversationID != cc.convID {
			return nil, errContextIdentity
		}
		existing[key] = row.ID
	}
	pending, err := imp.store.StoredMessagesContext(ctx, cc.sourceID, pendingContextFormat, ids)
	if err != nil {
		return nil, err
	}
	for i := range window {
		m := &window[i]
		row, found := rows[m.ID]
		visible := persistsMessageRow(m)
		if (found || visible) && strings.TrimSpace(m.SenderID) == "" {
			return nil, errContextIdentity
		}
		if visible && m.LinkedMessageID == m.ID {
			return nil, errContextIdentity
		}
		if found {
			if len(row.Raw) == 0 {
				row.Raw = pending[m.ID].Raw
			}
			if !imp.contextIdentity(ctx, row, m, m.ID == a.ID) {
				return nil, errContextIdentity
			}
			rows[m.ID] = row
		}
	}
	report := &ContextReport{
		CheckedAt: time.Now().UTC(), AnchorChanged: !sameJSON(rows[a.ID].Raw, a.Raw),
		BeforeGap: contextGap(pages.moreBefore), AfterGap: contextGap(pages.moreAfter),
	}
	var skippedBefore, skippedAfter bool
	floor := parseReconcileAfter(cc.cs.ReconcileAfter)
	parents := make(map[int64]string)
	sum := &ImportSummary{}
	pos := "before"
	for i := range window {
		m := &window[i]
		prior, found := rows[m.ID]
		if !found && m.Timestamp.Before(floor) {
			if pos == "after" {
				skippedAfter = true
			} else {
				skippedBefore = true
			}
			continue
		}
		if !persistsMessageRow(m) && !(found && m.IsDeleted && m.Type != "REACTION") {
			continue
		}
		same, err := imp.matchesArchive(ctx, cc, m, prior)
		if err != nil {
			return nil, errContextPartial
		}
		rewrite := !same || len(pending[m.ID].Raw) > 0 || prior.DeletedFromSourceAt.Valid
		if rewrite && !(m.ID == a.ID && a.IsDeleted) {
			// With no sync checkpoint, leave the previous evidence readable but
			// ineligible for matchesArchive until all derived writes succeed.
			if found && !m.IsDeleted && len(prior.Raw) > 0 {
				if err := imp.store.UpsertMessageRawWithFormatContext(ctx, prior.ID, prior.Raw, pendingContextFormat); err != nil {
					return nil, errContextPartial
				}
			}
			if err := imp.processMessageWithExisting(ctx, cc, m, false, existing, sum); err != nil || sum.Errors != 0 {
				return nil, errors.Join(ctx.Err(), errContextPartial)
			}
		}
		if prior.DeletedFromSourceAt.Valid && !m.IsDeleted {
			if err := imp.store.ClearMessageDeletedFromSourceContext(ctx, cc.sourceID, m.ID); err != nil {
				return nil, errContextPartial
			}
		}
		if m.ID == a.ID {
			pos = "anchor"
		}
		item := ContextMessage{ID: existing[m.ID], Timestamp: m.Timestamp.UTC(), Position: pos, Deleted: m.IsDeleted}
		if !m.IsDeleted {
			item.Snippet = textutil.SanitizeTerminal(textutil.PrefixRunes(bodyText(m), 100))
			item.RepliesToAnchor = m.LinkedMessageID == a.ID
			parents[item.ID] = m.LinkedMessageID
			// persistMessage queues rewritten links. Repair unchanged
			// children and clear links that the provider removed.
			if (!rewrite && m.LinkedMessageID != "") || (m.LinkedMessageID == "" && prior.ReplyToMessageID.Valid) {
				cc.cs.PendingReplies = append(cc.cs.PendingReplies, [2]string{m.ID, m.LinkedMessageID})
			}
		}
		report.Messages = append(report.Messages, item)
		if pos == "anchor" {
			pos = "after"
		}
	}
	imp.flushReplies(ctx, cc, sum)
	if sum.Errors != 0 || imp.store.RecomputeConversationStatsForConversationContext(ctx, cc.convID) != nil {
		return nil, errors.Join(ctx.Err(), errContextPartial)
	}

	// A provider tombstone prevents resolving the archive ID again.
	// Write it last so every partial refresh can be retried. Conversation
	// stats include provider tombstones and exclude only local deletions.
	if a.IsDeleted {
		if err := imp.processMessageWithExisting(ctx, cc, a, false, existing, sum); err != nil || sum.Errors != 0 {
			return nil, errors.Join(ctx.Err(), errContextPartial)
		}
	}
	const skipped = ". Messages skipped at keep-history boundary"
	if skippedBefore {
		report.BeforeGap += skipped
	}
	if skippedAfter {
		report.AfterGap += skipped
	}
	for i := range report.Messages {
		item := &report.Messages[i]
		parent := parents[item.ID]
		item.MissingParent = parent != "" && existing[parent] == 0
	}
	return report, nil
}
