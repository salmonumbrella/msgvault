package beeper

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.kenn.io/msgvault/internal/store"
)

func (c Chat) Observation() store.ProviderConversationObservation {
	return store.ProviderConversationObservation{SourceConversationID: c.ID, IsArchived: c.IsArchived,
		MarkedUnread: c.IsMarkedUnread, UnreadCount: c.UnreadCount, UnreadMentionsCount: c.UnreadMentionsCount,
		IsLowPriority: c.IsLowPriority, IsMuted: c.IsMuted, IsPinned: c.IsPinned}
}

type stateSource struct {
	id      int64
	account string
	stored  map[string]bool
}

// RefreshConversationState uses an unfiltered listing even on incremental imports.
// A shorter request deadline leaves time to commit completed pages.
func (i *Importer) RefreshConversationState(ctx context.Context, accounts []string, explicit bool, stop func() bool) (bool, error) {
	if len(accounts) == 0 {
		return false, nil
	}
	var errs []error
	var sources []stateSource
	for _, account := range accounts {
		src, err := i.store.GetSourceByTypeAndIdentifier(ctx, "beeper", account)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		ids, err := i.store.ProviderConversationIDsContext(ctx, src.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if len(ids) > 0 {
			sources = append(sources, stateSource{src.ID, account, ids})
		}
	}
	if len(sources) == 0 {
		return false, errors.Join(errs...)
	}
	requests := ctx
	if deadline, ok := ctx.Deadline(); ok && stop != nil {
		var cancel context.CancelFunc
		requests, cancel = context.WithDeadline(ctx, deadline.Add(-5*time.Second))
		defer cancel()
	}
	at := time.Now()
	seen := map[string]store.ProviderConversationObservation{}
	members := map[string]bool{}
	interrupted := func() error {
		if err := requests.Err(); err != nil {
			return err
		}
		if stop != nil && stop() {
			return errors.New("Beeper state refresh preempted")
		}
		return nil
	}
	list := func(account string) error {
		p := SearchChatsParams{AccountID: account}
		cursors := map[string]bool{}
		for {
			if err := interrupted(); err != nil {
				return err
			}
			page, err := i.client.SearchChats(requests, p)
			if err != nil {
				return err
			}
			for _, chat := range page.Items {
				seen[chat.ID] = chat.Observation()
				if chat.Merge != nil {
					for _, id := range chat.Merge.ChatIDs {
						members[id] = true
					}
				}
			}
			if !page.HasMore {
				return nil
			}
			if page.OldestCursor == "" || cursors[page.OldestCursor] {
				return errors.New("invalid Beeper state continuation cursor")
			}
			p.Cursor = page.OldestCursor
			cursors[p.Cursor] = true
		}
	}
	var scanErr error
	if explicit {
		for _, src := range sources {
			if scanErr = list(src.account); scanErr != nil {
				break
			}
		}
	} else {
		scanErr = list("")
	}
	gone := map[string]bool{}
	if scanErr == nil {
		missing := map[string]bool{}
		for _, src := range sources {
			for id, observed := range src.stored {
				if _, ok := seen[id]; !ok && (observed || members[id]) {
					missing[id] = true
				}
			}
		}
		for id := range missing {
			if scanErr = interrupted(); scanErr != nil {
				break
			}
			chat, err := i.client.GetChat(requests, id)
			switch {
			case errors.Is(err, ErrNotFound):
				gone[id] = true
			case err != nil:
				errs = append(errs, err)
			case chat.ID != id:
				errs = append(errs, errors.New("Beeper returned a different chat"))
			default:
				seen[id] = chat.Observation()
			}
		}
	}
	if scanErr == nil {
		scanErr = interrupted()
	}
	if scanErr != nil {
		clear(gone)
		errs = append(errs, scanErr)
	}
	changed := false
	for _, src := range sources {
		var observations []store.ProviderConversationObservation
		var removed []string
		for id := range src.stored {
			if o, ok := seen[id]; ok {
				observations = append(observations, o)
			} else if gone[id] {
				removed = append(removed, id)
			}
		}
		if len(observations)+len(removed) == 0 {
			continue
		}
		wrote, err := i.store.ObserveProviderConversationsContext(ctx, src.id, src.account, at, observations, removed)
		changed = changed || wrote
		if err != nil {
			errs = append(errs, fmt.Errorf("save Beeper source %d state: %w", src.id, err))
		}
	}
	return changed, errors.Join(errs...)
}
