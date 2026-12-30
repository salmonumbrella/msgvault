package msmail

import (
	"context"
	"errors"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/msgraph"
	"go.kenn.io/msgvault/internal/store"
)

// Changed checks completed folder deltas without consuming any cursor. Cron
// handles initial walks, new folders and expired links.
func (c *Client) Changed(ctx context.Context, st *store.Store, sourceID int64) (bool, error) {
	cursors, err := wakeCursors(ctx, st, sourceID)
	if err != nil {
		return false, err
	}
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

// wakeCursors returns the last successful sync's cursors, or none while checks
// are paused.
func wakeCursors(ctx context.Context, st *store.Store, sourceID int64) (map[string]string, error) {
	cursors := map[string]string{}
	if _, err := st.GetActiveSync(sourceID); err == nil {
		return cursors, nil
	} else if !errors.Is(err, store.ErrSyncRunNotFound) {
		return nil, err
	}
	run, err := st.GetLatestSyncContext(ctx, sourceID, 0)
	if errors.Is(err, store.ErrSyncRunNotFound) {
		return cursors, nil
	}
	if err != nil {
		return nil, err
	}
	// The wait bounds full syncs while a failure persists.
	if run.Status != store.SyncStatusCompleted &&
		(!run.CompletedAt.Valid || time.Since(run.CompletedAt.Time) < 15*time.Minute) {
		return cursors, nil
	}
	run, err = st.GetLastSuccessfulSyncByType(ctx, sourceID, SourceType)
	if errors.Is(err, store.ErrSyncRunNotFound) {
		return cursors, nil
	}
	if err != nil {
		return nil, err
	}
	if run.CursorAfter.Valid {
		mergeCursors(cursors, run.CursorAfter.String)
	}
	return cursors, nil
}
