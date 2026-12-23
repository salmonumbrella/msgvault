package msmail

import (
	"context"
	"errors"
	"strings"

	"go.kenn.io/msgvault/internal/msgraph"
	"go.kenn.io/msgvault/internal/store"
)

// Changed checks completed folder deltas without consuming any cursor. Cron
// handles initial walks, new folders and expired links.
func (c *Client) Changed(ctx context.Context, st *store.Store, sourceID int64) (bool, error) {
	run, err := st.GetLatestSyncContext(ctx, sourceID, 0)
	if errors.Is(err, store.ErrSyncRunNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if run.Status != store.SyncStatusCompleted || !run.CursorAfter.Valid {
		return false, nil
	}
	cursors := map[string]string{}
	mergeCursors(cursors, run.CursorAfter.String)
	for folder, cursor := range cursors {
		link, ok := strings.CutPrefix(cursor, categoryDeltaPrefix)
		if !ok || link == "" || strings.HasPrefix(folder, retryPrefix) {
			continue
		}
		var changed bool
		_, _, err := msgraph.PageThroughLimit(ctx, c.Client, link, 1, func(messages []DeltaMessage) {
			changed = len(messages) > 0
		})
		if errors.Is(err, msgraph.ErrGone) || errors.Is(err, msgraph.ErrNotFound) {
			continue
		}
		if err != nil || changed {
			return changed, err
		}
	}
	return false, nil
}
