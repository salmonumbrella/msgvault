package imessage

import (
	"context"
	"fmt"
	"slices"

	"go.kenn.io/msgvault/internal/store"
)

func (c *Client) fullRead() bool {
	return c.afterROWID == 0 && c.afterDate.IsZero() && c.beforeDate.IsZero() && c.limit == 0
}

// Only fixed Messages table names are passed here. Older databases may lack either feed.
func (c *Client) readDeletedGUIDs(ctx context.Context, table string) (map[string]bool, error) {
	columns, err := c.sourceColumns(ctx, table)
	if err != nil || len(columns) == 0 {
		return nil, err
	}
	if !columns["guid"] {
		return nil, fmt.Errorf("%s has no guid column", table)
	}
	rows, err := c.db.QueryContext(ctx, "SELECT COALESCE(guid, '') FROM "+table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	guids := make(map[string]bool)
	for rows.Next() {
		var guid string
		if err := rows.Scan(&guid); err != nil {
			return nil, err
		}
		if guid != "" {
			guids[guid] = true
		}
	}
	return guids, rows.Err()
}

type deletionCandidate struct {
	guid string
}

type deletionScan struct {
	candidates   map[string]deletionCandidate // keyed by source_message_id (ROWID)
	liveMessages map[string]bool
}

func (c *Client) deletionCandidates(ctx context.Context, s *store.Store, sourceID int64) (*deletionScan, error) {
	messages, err := c.readDeletedGUIDs(ctx, "sync_deleted_messages")
	if err != nil {
		return nil, fmt.Errorf("read deleted messages: %w", err)
	}
	chats, err := c.readDeletedGUIDs(ctx, "sync_deleted_chats")
	if err != nil {
		return nil, fmt.Errorf("read deleted chats: %w", err)
	}
	if len(chats) > 0 {
		if err := c.removeLiveChats(ctx, chats); err != nil {
			return nil, err
		}
	}
	d := &deletionScan{
		candidates:   make(map[string]deletionCandidate),
		liveMessages: make(map[string]bool),
	}
	if len(messages) == 0 && len(chats) == 0 {
		return d, nil
	}
	var after int64
	for {
		page, err := s.ListArchivedMessagesRawPageContext(ctx, sourceID, rawFormatIMessage, after, c.pageSize)
		if err != nil {
			return nil, fmt.Errorf("scan archived iMessages for deletions: %w", err)
		}
		if len(page) == 0 {
			return d, nil
		}
		for _, item := range page {
			guid, chatGUID := archivedGUIDs(item.Raw)
			if messages[guid] || chats[chatGUID] {
				d.candidates[item.SourceMessageID] = deletionCandidate{guid: guid}
				if guid != "" {
					d.liveMessages[guid] = false
				}
			}
		}
		after = page[len(page)-1].MessageID
	}
}

func (c *Client) removeLiveChats(ctx context.Context, chats map[string]bool) error {
	rows, err := c.db.QueryContext(ctx, `SELECT COALESCE(guid, '') FROM chat`)
	if err != nil {
		return fmt.Errorf("read live chats: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var guid string
		if err := rows.Scan(&guid); err != nil {
			return fmt.Errorf("read live chats: %w", err)
		}
		delete(chats, guid)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read live chats: %w", err)
	}
	return nil
}

func (d *deletionScan) observeLive(id string, msg *messageRow) {
	// Older archived rows may have a chat GUID but no message GUID.
	delete(d.candidates, id)
	if _, tracked := d.liveMessages[msg.GUID]; tracked {
		d.liveMessages[msg.GUID] = true
	}
}

// noteRetracted only looks back when a new retraction introduces a GUID. This
// preserves earlier live duplicates without retaining every live GUID in memory.
func (c *Client) noteRetracted(ctx context.Context, d *deletionScan, id string, msg *messageRow, retracted bool, stored store.StoredMessage) error {
	if d == nil || !retracted || stored.DeletedFromSourceAt.Valid {
		return nil
	}
	if msg.GUID != "" {
		if _, tracked := d.liveMessages[msg.GUID]; !tracked {
			live, err := c.hasEarlierLiveRevision(ctx, msg)
			if err != nil {
				return fmt.Errorf("find earlier live iMessage: %w", err)
			}
			d.liveMessages[msg.GUID] = live
		}
	}
	d.candidates[id] = deletionCandidate{guid: msg.GUID}
	return nil
}

func (c *Client) hasEarlierLiveRevision(ctx context.Context, msg *messageRow) (bool, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT `+c.revisionColumns+` FROM message m WHERE m.guid = ? AND m.ROWID < ?`, msg.GUID, msg.ROWID)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var edited, retracted int64
		var summary []byte
		if err := rows.Scan(&edited, &retracted, &summary); err != nil {
			return false, err
		}
		if !parseRevisions(summary).fullyRetracted() {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (d *deletionScan) apply(ctx context.Context, s *store.Store, sourceID int64) error {
	ids := make([]string, 0, len(d.candidates))
	for id := range d.candidates {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		candidate := d.candidates[id]
		if d.liveMessages[candidate.guid] {
			continue
		}
		if err := s.MarkMessageDeletedContext(ctx, sourceID, id); err != nil {
			return fmt.Errorf("mark iMessage %s deleted: %w", id, err)
		}
	}
	return nil
}
