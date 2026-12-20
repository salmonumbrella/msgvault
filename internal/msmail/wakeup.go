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
	run, err := st.GetLastSuccessfulSyncContext(ctx, sourceID)
	if errors.Is(err, store.ErrSyncRunNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !run.CursorAfter.Valid {
		return false, nil
	}
	cursors := map[string]string{}
	mergeCursors(cursors, run.CursorAfter.String)
	for folder, cursor := range cursors {
		link, ok := strings.CutPrefix(cursor, categoryDeltaPrefix)
		if !ok || strings.HasPrefix(folder, retryPrefix) {
			continue
		}
		for link != "" {
			page, err := c.DeltaPage(ctx, link)
			if errors.Is(err, msgraph.ErrGone) || errors.Is(err, msgraph.ErrNotFound) {
				break
			}
			if err != nil {
				return false, err
			}
			if len(page.Value) > 0 {
				return true, nil
			}
			link = page.NextLink
		}
	}
	return false, nil
}
