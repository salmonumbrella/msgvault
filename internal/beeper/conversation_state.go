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
	id     int64
	stored map[string]bool
}

// RefreshConversationState reports whether a listing started, including failed attempts.
func (i *Importer) RefreshConversationState(ctx context.Context, accounts []*store.Source, account string, opts ImportOptions) (bool, error) {
	var errs []error
	var sources []stateSource
	for _, src := range accounts {
		ids, err := i.store.SourceConversationObservationsContext(ctx, src.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if len(ids) > 0 {
			sources = append(sources, stateSource{src.ID, ids})
		}
	}
	if len(sources) == 0 {
		return false, errors.Join(errs...)
	}
	if opts.stopRequested() || ctx.Err() != nil {
		return false, errors.Join(append(errs, errBeeperEnumerationStopped)...)
	}
	at := time.Now()
	seen := map[string]store.ProviderConversationObservation{}
	members := map[string]bool{}
	requestCtx, cancel := opts.requestContext(ctx)
	params := SearchChatsParams{AccountID: account}
	var scanErr error
	for {
		page, err := i.client.SearchChats(requestCtx, params)
		if err != nil {
			scanErr = err
			break
		}
		for _, chat := range page.Items {
			seen[chat.ID] = chat.Observation()
			if chat.Merge != nil {
				for _, id := range chat.Merge.ChatIDs {
					members[id] = true
				}
			}
		}
		if !page.HasMore || page.OldestCursor == "" {
			break
		}
		if opts.stopRequested() {
			scanErr = errBeeperEnumerationStopped
			break
		}
		params.Cursor = page.OldestCursor
	}
	cancel()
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
			if opts.stopRequested() {
				scanErr = errBeeperEnumerationStopped
				break
			}
			requestCtx, cancel := opts.requestContext(ctx)
			chat, err := i.client.GetChat(requestCtx, id)
			cancel()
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
	// Save completed pages even if the listing was interrupted.
	saveCtx, cancelSave := opts.finalizeContext(ctx)
	defer cancelSave()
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
		err := i.store.ObserveProviderConversationsContext(saveCtx, src.id, at, observations, removed)
		if err != nil {
			errs = append(errs, fmt.Errorf("save Beeper source %d state: %w", src.id, err))
		}
	}
	return true, errors.Join(errs...)
}
