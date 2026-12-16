package slack

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/store"
)

// tsTime is deliberately tolerant for ordinary ingestion. Absence only proves
// anything for an exact, canonical Slack identity.
func validSlackTS(ts string) bool {
	return ts != "" && !strings.HasPrefix(ts, "-") && tsFormat(tsTime(ts)) == ts
}

func (p HistoryParams) contains(ts string) bool {
	return !tsLess(ts, p.Oldest) && !tsLess(p.Latest, ts)
}

func (m *Message) validIdentity(channelID string) bool {
	if m.Type != "message" || !validSlackTS(m.TS) || m.ReplyCount < 0 || (m.Channel != "" && m.Channel != channelID) {
		return false
	}
	if m.IsThreadReply() {
		return validSlackTS(m.ThreadTS) && tsLess(m.ThreadTS, m.TS)
	}
	return m.Subtype != "thread_broadcast" && m.Subtype != "reply_broadcast"
}

type rescanListing struct {
	roots       map[string]bool
	present     map[string]bool
	complete    bool
	paged       bool
	lastTS      string
	latestReply string
	remaining   int
}

// accept validates ordering across page boundaries as well as ownership.
// Replies always lead with the requested parent, even below the oldest bound.
func (l *rescanListing) accept(p HistoryParams, root string, page *HistoryPage) bool {
	if page.Messages == nil || len(page.Messages) > historyPageLimit ||
		(root != "" && p.Cursor == "" && len(page.Messages) == 0) {
		return false
	}
	for i := range page.Messages {
		m := &page.Messages[i]
		if !m.validIdentity(p.ChannelID) {
			return false
		}
		switch {
		case root == "":
			if !p.contains(m.TS) || (l.lastTS != "" && !tsLess(m.TS, l.lastTS)) {
				return false
			}
		case l.lastTS == "":
			if m.TS != root || m.IsThreadReply() {
				return false
			}
			if m.LatestReply != "" {
				if !validSlackTS(m.LatestReply) || !tsLess(root, m.LatestReply) {
					return false
				}
				if p.contains(m.LatestReply) {
					l.latestReply = m.LatestReply
				}
			}
			// A count cannot prove coverage, but a short listing contradicts
			// it when the entire thread should fit between our pins.
			if p.contains(root) && (m.LatestReply == "" || l.latestReply != "") {
				l.remaining = m.ReplyCount
			}
		default:
			if !m.IsThreadReply() || m.ThreadTS != root || !p.contains(m.TS) || !tsLess(l.lastTS, m.TS) {
				return false
			}
			l.remaining--
		}
		l.lastTS = m.TS
	}
	return true
}

// Persist validated pages as they arrive. Only a complete listing certifies
// absence. A failed thread leaves other scopes independent.
func (imp *Importer) rescanListing(ctx context.Context, cc *convScope, p HistoryParams, root string, sum *ImportSummary) (rescanListing, error) {
	item, gone := cc.channelID, "slack_channel_gone"
	if root != "" {
		item, gone = sourceMessageID(cc.channelID, root), "slack_thread_gone"
	}
	listing := rescanListing{present: map[string]bool{}}
	if root == "" {
		listing.roots = map[string]bool{}
	}
	cursors := map[string]bool{}
	for {
		if err := ctx.Err(); err != nil {
			return listing, err
		}
		page, err := imp.client.messagePage(ctx, p, root, historyPageLimit)
		if err == nil {
			switch {
			case cursors[page.NextCursor] || strings.TrimSpace(page.NextCursor) != page.NextCursor:
				err = errors.New("invalid Slack rescan cursor")
			case !listing.accept(p, root, page):
				err = errors.New("invalid Slack rescan messages")
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				return listing, ctx.Err()
			}
			if errors.Is(err, ErrNotFound) {
				cc.channelUnreadable = errors.Is(err, ErrChannelNotFound)
				imp.recordItem(ctx, cc.syncID, item, "maintenance", store.SyncRunItemStatusSkipped, gone, err)
			} else {
				imp.recordFetchError(ctx, cc, item, "maintenance", err, sum)
			}
			return listing, nil
		}
		// Slack includes the parent even below oldest. Keep explicit
		// tombstones, but don't refresh a live parent outside the window.
		if root != "" && p.Cursor == "" && !p.contains(root) && page.Messages[0].Subtype != "tombstone" {
			page.Messages = page.Messages[1:]
		}
		for i := range page.Messages {
			m := &page.Messages[i]
			listing.present[m.TS] = true
			if root == "" && m.IsThreadRoot() {
				listing.roots[m.TS] = true
			}
		}
		if err := imp.processRescanPage(ctx, cc, page.Messages, sum); err != nil {
			return listing, err
		}
		if page.Limited {
			imp.recordItem(ctx, cc.syncID, item, "maintenance", store.SyncRunItemStatusSkipped, "slack_history_limited", nil)
			return listing, nil
		}
		if page.NextCursor == "" {
			if listing.remaining > 0 || (listing.latestReply != "" && listing.lastTS != listing.latestReply) {
				imp.recordItem(ctx, cc.syncID, item, "maintenance", store.SyncRunItemStatusSkipped, "slack_thread_count_mismatch", nil)
				return listing, nil
			}
			listing.complete = true
			listing.paged = p.Cursor != ""
			return listing, nil
		}
		cursors[page.NextCursor] = true
		// An exact timestamp recheck must fit on a single page.
		if p.Oldest == p.Latest || (root == "" && len(cursors) == maxRescanPages) {
			imp.recordItem(ctx, cc.syncID, item, "maintenance", store.SyncRunItemStatusSkipped, "slack_history_truncated", nil)
			return listing, nil
		}
		p.Cursor = page.NextCursor
	}
}

// Keep explicit maintenance's full refresh. Ordinary rescans can skip a
// byte-identical snapshot unless it needs media, a reply link or a mark change.
func (imp *Importer) processRescanPage(ctx context.Context, cc *convScope, msgs []Message, sum *ImportSummary) error {
	if cc.opts.Maintenance || len(msgs) == 0 {
		return imp.processPage(ctx, cc, msgs, sum)
	}
	ids := make([]string, len(msgs))
	for i := range msgs {
		ids[i] = sourceMessageID(cc.channelID, msgs[i].TS)
	}
	archived, err := imp.store.StoredMessagesContext(ctx, cc.sourceID, "slack_json", ids)
	if err != nil {
		return err
	}
	changed := msgs[:0]
	for i := range msgs {
		m := &msgs[i]
		prior, ok := archived[ids[i]]
		if ok && prior.ConversationID == cc.convID && !prior.DeletedFromSourceAt.Valid &&
			m.Subtype != "tombstone" && len(m.Files) == 0 && !prior.HasAttachments &&
			(!m.IsThreadReply() || prior.ReplyToMessageID.Valid) && bytes.Equal(prior.Raw, m.Raw) {
			continue
		}
		changed = append(changed, *m)
	}
	return imp.processPage(ctx, cc, changed, sum)
}

func (imp *Importer) rescanHead(ctx context.Context, cc *convScope, oldest string, sum *ImportSummary) (retErr error) {
	defer func() {
		if ctx.Err() == nil {
			_, err := imp.store.RefreshConversationPolicyIfNeeded(ctx, []int64{cc.convID}, imp.now())
			retErr = errors.Join(retErr, err)
		}
	}()
	p := HistoryParams{ChannelID: cc.channelID, Oldest: oldest, Latest: cc.rescanLatest, Inclusive: true}
	history, err := imp.rescanListing(ctx, cc, p, "", sum)
	if err != nil || cc.refusedRecorded || cc.channelUnreadable {
		return err
	}
	// Even capped history can lead to positive reply repairs. Neither it
	// nor an incomplete thread can establish that a reply disappeared.
	canMark := history.complete && imp.ownerID == cc.opts.UserID
	var staged []string
	// A removal between offset-based pages can hide a live message even
	// when timestamps are ordered. Recheck only absent IDs, without cursors.
	// Leave excess candidates for later runs rather than spending unbounded
	// requests on a mass disappearance.
	checksLeft := 25

	// sent_at only narrows the indexed scan. Allow for lost subsecond
	// precision at either edge, then compare channel-qualified IDs exactly.
	from, to := tsTime(oldest).Add(-time.Second), tsTime(p.Latest).Add(time.Second)
	var after store.SlackRescanMessage
	var thread rescanListing
	var root string
	for {
		rows, err := imp.store.ListSlackRescanMessagesContext(ctx, cc.sourceID, cc.convID, from, to, after, historyPageLimit, cc.opts.NoThreads)
		if err != nil {
			return fmt.Errorf("list Slack rescan candidates: %w", err)
		}
		var missing []store.SlackRescanMessage
	rowsLoop:
		for _, row := range rows {
			ts, ok := strings.CutPrefix(row.SourceMessageID, cc.channelID+":")
			if !ok || !validSlackTS(ts) || !p.contains(ts) {
				continue
			}
			if row.RootID != 0 {
				parent, ok := strings.CutPrefix(row.RootSourceMessageID, cc.channelID+":")
				if !ok || !validSlackTS(parent) || !tsLess(parent, ts) {
					continue
				}
				if root != parent {
					root = parent
					delete(history.roots, root)
					thread, err = imp.rescanListing(ctx, cc, p, root, sum)
					if err != nil {
						return err
					}
					if cc.refusedRecorded || cc.channelUnreadable {
						return nil
					}
					// Linked replies come before their top-level parent.
					// Protect a parent returned only by replies.
					if thread.present[root] {
						history.present[root] = true
					}
				}
				if !thread.complete || thread.present[ts] {
					continue
				}
			}
			// History also contains broadcasts. Earlier ordinary walks and
			// the search sweep are not evidence for this pinned listing.
			if !canMark || row.Marked || history.present[ts] {
				continue
			}
			var scopes []string
			if history.paged {
				scopes = append(scopes, "") // Includes broadcast replies.
			}
			if row.RootID != 0 && thread.paged {
				scopes = append(scopes, root)
			}
			for _, scope := range scopes {
				if checksLeft == 0 {
					continue rowsLoop
				}
				checksLeft--
				pin := p
				pin.Oldest, pin.Latest = ts, ts
				check, err := imp.rescanListing(ctx, cc, pin, scope, sum)
				if err != nil || cc.refusedRecorded || cc.channelUnreadable {
					return err
				}
				if !check.complete || check.present[ts] {
					continue rowsLoop
				}
			}
			missing = append(missing, row)
		}
		if err := imp.stageMissing(ctx, cc, missing, &staged); err != nil {
			return err
		}
		if len(rows) < historyPageLimit {
			break
		}
		after = rows[len(rows)-1]
	}

	// Newly threaded roots may have no linked replies in the archive yet.
	if !cc.opts.NoThreads {
		for root := range history.roots {
			if _, err := imp.rescanListing(ctx, cc, p, root, sum); err != nil {
				return err
			}
			if cc.refusedRecorded || cc.channelUnreadable {
				return nil
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The sync-scoped store fences and commits all chunks in one transaction.
	return imp.store.MarkMessagesDeletedBatch(ctx, cc.sourceID, staged)
}

// The link alone is insufficient: an orphan reply can have a NULL parent,
// and an interrupted write can leave a placeholder without a raw snapshot.
func (imp *Importer) stageMissing(ctx context.Context, cc *convScope, rows []store.SlackRescanMessage, staged *[]string) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]int64, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	raw, err := imp.store.GetMessageRawsContext(ctx, ids)
	if err != nil {
		return err
	}
	for _, row := range rows {
		var m Message
		if json.Unmarshal(raw[row.ID], &m) != nil || !m.validIdentity(cc.channelID) ||
			sourceMessageID(cc.channelID, m.TS) != row.SourceMessageID {
			continue
		}
		if m.IsThreadReply() != (row.RootID != 0) ||
			(m.IsThreadReply() && sourceMessageID(cc.channelID, m.ThreadTS) != row.RootSourceMessageID) {
			continue
		}
		*staged = append(*staged, row.SourceMessageID)
	}
	return nil
}
