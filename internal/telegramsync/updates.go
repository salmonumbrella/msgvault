package telegramsync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textutil"
)

// Read updates before history. An absent message will arrive with its current
// text through history, independently of how far this run gets before pausing.
func (s *syncState) syncEdits(ctx context.Context, api *tg.Client, st *store.Store, sourceID int64, dialogs []Dialog, allowAccountPeer func(string) bool, summary *SyncSummary, save func() error) error {
	selected := make(map[string]bool, len(dialogs))
	for _, d := range dialogs {
		selected[d.Key] = true
		// Capture even channels the history loop won't reach on a limited run.
		if _, ok := d.input.(*tg.InputPeerChannel); ok && s.Channels[d.Key] == 0 && d.pts > 0 {
			s.Channels[d.Key] = d.pts
		}
	}
	if s.Pts == 0 {
		state, err := api.UpdatesGetState(ctx)
		if err != nil {
			return asFloodWait(err)
		}
		s.Pts, s.Qts, s.Date = state.Pts, state.Qts, state.Date
		return save()
	}
	for {
		page, err := api.UpdatesGetDifference(ctx, &tg.UpdatesGetDifferenceRequest{Pts: s.Pts, Qts: s.Qts, Date: s.Date})
		if err != nil {
			return asFloodWait(err)
		}
		var updates []tg.UpdateClass
		next := tg.UpdatesState{Pts: s.Pts, Qts: s.Qts, Date: s.Date}
		final := true
		switch p := page.(type) {
		case *tg.UpdatesDifferenceEmpty:
			next.Date = p.Date
		case *tg.UpdatesDifferenceSlice:
			updates, next, final = p.OtherUpdates, p.IntermediateState, false
		case *tg.UpdatesDifference:
			updates, next = p.OtherUpdates, p.State
		case *tg.UpdatesDifferenceTooLong:
			summary.EditGaps = append(summary.EditGaps, "private chats and groups")
			next.Pts, final = p.Pts, false
		}
		if !final && next.Pts == s.Pts && next.Qts == s.Qts && next.Date == s.Date {
			return errors.New("telegram updates did not advance")
		}
		if err := applyUpdates(ctx, st, sourceID, selected, allowAccountPeer, true, updates); err != nil {
			return err
		}
		s.Pts, s.Qts, s.Date = next.Pts, next.Qts, next.Date
		if err := save(); err != nil || final {
			return err
		}
	}
}

func (s *syncState) syncChannelEdits(ctx context.Context, api *tg.Client, st *store.Store, sourceID int64, d Dialog, channel *tg.InputPeerChannel, summary *SyncSummary, save func() error) error {
	pts := s.Channels[d.Key]
	if pts == 0 || pts == d.pts {
		return nil
	}
	req := &tg.UpdatesGetChannelDifferenceRequest{
		Channel: &tg.InputChannel{ChannelID: channel.ChannelID, AccessHash: channel.AccessHash},
		Filter:  &tg.ChannelMessagesFilterEmpty{}, Pts: pts, Limit: defaultPageSize,
	}
	for {
		page, err := api.UpdatesGetChannelDifference(ctx, req)
		if err != nil {
			return asFloodWait(err)
		}
		var updates []tg.UpdateClass
		var next int
		switch p := page.(type) {
		case *tg.UpdatesChannelDifferenceEmpty:
			next = p.Pts
		case *tg.UpdatesChannelDifference:
			updates, next = p.OtherUpdates, p.Pts
		case *tg.UpdatesChannelDifferenceTooLong:
			summary.EditGaps = append(summary.EditGaps, d.Key)
			if dialog, ok := p.Dialog.(*tg.Dialog); ok {
				next = dialog.Pts
			}
		}
		if next == 0 || (!page.GetFinal() && next == req.Pts) {
			return errors.New("telegram channel updates did not advance")
		}
		if err := applyUpdates(ctx, st, sourceID, map[string]bool{d.Key: true}, nil, false, updates); err != nil {
			return err
		}
		s.Channels[d.Key], req.Pts = next, next
		if err := save(); err != nil || page.GetFinal() {
			return err
		}
	}
}

func applyUpdates(ctx context.Context, st *store.Store, sourceID int64, selected map[string]bool, allowAccountPeer func(string) bool, accountPage bool, updates []tg.UpdateClass) error {
	if err := applyEdits(ctx, st, sourceID, selected, updates); err != nil {
		return err
	}
	if err := applyDeletions(ctx, st, sourceID, selected, allowAccountPeer, accountPage, updates); err != nil {
		return fmt.Errorf("mark Telegram deletions: %w", err)
	}
	return nil
}

var accountPeerKey = regexp.MustCompile(`^(user|chat)[1-9][0-9]*$`)

func applyDeletions(ctx context.Context, st *store.Store, sourceID int64, selected map[string]bool, allowAccountPeer func(string) bool, accountPage bool, updates []tg.UpdateClass) error {
	const batchSize = 256
	keys := make([]string, 0, batchSize)
	flush := func() error {
		if err := st.MarkMessagesDeletedBatch(ctx, sourceID, keys); err != nil {
			return err
		}
		keys = keys[:0]
		return nil
	}
	add := func(peer string, id int) error {
		if id <= 0 {
			return nil
		}
		keys = append(keys, peer+":"+strconv.Itoa(id))
		if len(keys) == batchSize {
			return flush()
		}
		return nil
	}
	var numbers []int
	for _, update := range updates {
		switch u := update.(type) {
		case *tg.UpdateDeleteMessages:
			if accountPage {
				numbers = append(numbers, u.Messages...)
			}
		case *tg.UpdateDeleteChannelMessages:
			peer := peerKey(&tg.PeerChannel{ChannelID: u.ChannelID})
			if selected[peer] {
				for _, id := range u.Messages {
					if err := add(peer, id); err != nil {
						return err
					}
				}
			}
		}
	}
	if len(numbers) > 0 {
		// Archived conversations include dialogs Telegram no longer lists.
		peers, err := st.ListSourceConversationIDsContext(ctx, sourceID)
		if err != nil {
			return err
		}
		for _, peer := range peers {
			if !accountPeerKey.MatchString(peer) || !allowAccountPeer(peer) {
				continue
			}
			for _, id := range numbers {
				if err := add(peer, id); err != nil {
					return err
				}
			}
		}
	}
	return flush()
}

func applyEdits(ctx context.Context, st *store.Store, sourceID int64, selected map[string]bool, updates []tg.UpdateClass) error {
	var keys []string
	edits := make(map[string]*tg.Message)
	for _, update := range updates {
		var raw tg.MessageClass
		switch u := update.(type) {
		case *tg.UpdateEditMessage:
			raw = u.Message
		case *tg.UpdateEditChannelMessage:
			raw = u.Message
		default:
			continue
		}
		msg, ok := raw.(*tg.Message)
		if !ok {
			continue
		}
		peer := peerKey(msg.PeerID)
		if !selected[peer] {
			continue
		}
		key := peer + ":" + strconv.Itoa(msg.ID)
		if _, seen := edits[key]; !seen {
			keys = append(keys, key)
		}
		edits[key] = msg
	}
	if len(keys) == 0 {
		return nil
	}
	stored, err := st.StoredMessagesContext(ctx, sourceID, rawPayloadFormat, keys)
	if err != nil {
		return err
	}
	var batch []*store.MessagePersistData
	for _, key := range keys {
		old, ok := stored[key]
		if !ok {
			continue
		}
		msg := edits[key]
		// History may have imported a newer version after an earlier page failed.
		var prior tg.Message
		if prior.Decode(&bin.Buffer{Buf: old.Raw}) == nil && prior.EditDate > msg.EditDate {
			continue
		}
		mapped, err := mapMessage(msg, Dialog{}, "", "", names{})
		if err != nil {
			return err
		}
		text := mapped.Text
		snippet := textutil.PrefixRunes(strings.TrimSpace(text), 200)
		batch = append(batch, &store.MessagePersistData{
			Message: &store.Message{
				SourceID: sourceID, SourceMessageID: key, MessageType: old.MessageType,
				ConversationID: old.ConversationID, SenderID: old.SenderID, IsFromMe: old.SourceIsFromMe.Bool,
				SentAt: old.SentAt, InternalDate: old.InternalDate, ReplyToMessageID: old.ReplyToMessageID,
				Snippet: sql.NullString{String: snippet, Valid: snippet != ""}, SizeEstimate: int64(len(text)),
				PreserveAttachmentStats: true,
			},
			Edited: mapped.EditedUnixtime != "", PreserveLabels: true, RawMIME: mapped.RawPayload, RawFormat: rawPayloadFormat,
			BodyText: sql.NullString{String: text, Valid: text != ""}, FTS: &store.FTSDoc{Body: text},
		})
	}
	if len(batch) == 0 {
		return nil
	}
	_, err = st.PersistMessagesContext(ctx, batch)
	return err
}
