package sync

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"go.kenn.io/msgvault/internal/gmail"
	"go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/rederive"
	"go.kenn.io/msgvault/internal/store"
)

func init() {
	rederive.Register(sourceTypeIMAP, "v1", removeIMAPNotices)
}

func removeIMAPNotices(ctx context.Context, s *store.Store, sourceID int64, progress func(string)) (*rederive.Summary, error) {
	sum := &rederive.Summary{}
	ids, err := s.MessageIDsBySubjectPrefix(ctx, sourceID, mime.RetrievalNoticePrefix)
	if err != nil {
		return sum, err
	}
	removed := 0
	defer func() {
		if removed > 0 {
			slog.InfoContext(ctx, "Removed archived Outlook retrieval-failure notices", "source_id", sourceID, "count", removed)
			if progress != nil {
				progress(fmt.Sprintf("archived Outlook retrieval-failure notices removed: %d", removed))
			}
		}
	}()
	for batch := range slices.Chunk(ids, 100) {
		raws, err := s.GetMessageRawsContext(ctx, batch)
		if err != nil {
			return sum, err
		}
		var notices []int64
		for _, id := range batch {
			sum.MessagesScanned++
			if mime.IsRetrievalNotice(raws[id]) {
				notices = append(notices, id)
			}
		}
		if err := s.PurgeIMAPNotices(ctx, sourceID, notices); err != nil {
			return sum, fmt.Errorf("remove archived IMAP notices: %w", err)
		}
		removed += len(notices)
	}
	return sum, nil
}

// recordUndeliverable counts each unresolved message once across retries.
func (s *Syncer) recordUndeliverable(ctx context.Context, sourceID, syncID int64, id string) error {
	const kind = "undeliverable"
	if s.undeliverable == nil {
		items, err := s.store.ListUnresolvedSyncItemErrors(ctx, sourceID)
		if err != nil {
			return err
		}
		s.undeliverable = make(map[string]bool)
		for _, item := range items {
			if item.ErrorKind == kind {
				s.undeliverable[item.SourceMessageID] = true
			}
		}
	}
	if s.undeliverable[id] {
		return nil
	}
	if err := s.writeSyncItem(syncID, id, syncItemPhaseFetch, store.SyncRunItemStatusError, kind, gmail.ErrMessageUndeliverable); err != nil {
		return err
	}
	s.undeliverable[id] = true
	return nil
}
