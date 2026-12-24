package sync

import (
	"context"
	"fmt"
	"slices"

	"go.kenn.io/msgvault/internal/gmail"
	"go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/rederive"
	"go.kenn.io/msgvault/internal/store"
)

// removeIMAPNotices runs under the source sync lock before folder state is loaded.
func (s *Syncer) removeIMAPNotices(ctx context.Context, src *store.Source) error {
	key := rederive.LedgerKey(src.SourceType, src.Identifier, "imap-notices-v1")
	applied, err := s.store.IsMigrationAppliedContext(ctx, key, 1)
	if err != nil || applied {
		return err
	}
	ids, err := s.store.MessageIDsBySubjectPrefix(ctx, src.ID, mime.RetrievalNoticePrefix)
	if err != nil {
		return err
	}
	removed, unreadable := 0, 0
	for batch := range slices.Chunk(ids, 100) {
		raws, err := s.store.GetMessageRawsContext(ctx, batch)
		if err != nil {
			return err
		}
		unreadable += len(batch) - len(raws)
		var notices []int64
		for _, id := range batch {
			if mime.IsRetrievalNotice(raws[id]) {
				notices = append(notices, id)
			}
		}
		if err := s.store.PurgeIMAPNotices(ctx, src.ID, notices); err != nil {
			return fmt.Errorf("purge IMAP notices: %w", err)
		}
		removed += len(notices)
	}
	if removed > 0 {
		s.logger.InfoContext(ctx, "Removed archived Outlook retrieval-failure notices", "source_id", src.ID, "count", removed)
	}
	if unreadable > 0 {
		return fmt.Errorf("%d unreadable message originals", unreadable)
	}
	return s.store.MarkMigrationAppliedContext(ctx, key, 1)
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
