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
func (i *Importer) RefreshConversationState(ctx context.Context, accounts []string, explicit bool) (bool, error) {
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
		held, err := i.store.ListSourceConversationIDsContext(ctx, src.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		ids, err := i.store.ProviderObservedConversationIDsContext(ctx, src.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, id := range held {
			if _, ok := ids[id]; !ok {
				ids[id] = false
			}
		}
		if len(ids) > 0 {
			sources = append(sources, stateSource{src.ID, account, ids})
		}
	}
	if len(sources) == 0 {
		return false, errors.Join(errs...)
	}
	at := time.Now()
	seen := map[string]store.ProviderConversationObservation{}
	members := map[string]bool{}
	list := func(account string) error {
		return i.client.AllChats(ctx, SearchChatsParams{AccountID: account}, func(chat Chat) error {
			seen[chat.ID] = chat.Observation()
			if chat.Merge != nil {
				for _, id := range chat.Merge.ChatIDs {
					members[id] = true
				}
			}
			return nil
		})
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
			chat, err := i.client.GetChat(ctx, id)
			switch {
			case errors.Is(err, ErrNotFound):
				gone[id] = true
			case err != nil:
				errs = append(errs, err)
			case chat.ID != id:
				errs = append(errs, errors.New("beeper returned a different chat"))
			default:
				seen[id] = chat.Observation()
			}
		}
	}
	if scanErr != nil {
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
		wrote, err := i.store.ObserveProviderConversationsContext(ctx, src.id, at, observations, removed)
		changed = changed || wrote
		if err != nil {
			errs = append(errs, fmt.Errorf("save Beeper source %d state: %w", src.id, err))
		}
	}
	return changed, errors.Join(errs...)
}
