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

// Only fixed Messages table names are passed here. Older databases may
// lack either feed or its GUID column.
func (c *Client) readDeletedGUIDs(ctx context.Context, table string) (map[string]bool, error) {
	columns, err := c.sourceColumns(ctx, table)
	if err != nil || !columns["guid"] {
		return nil, err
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
	// Set only when the chat feed is the sole evidence of deletion.
	chatGUID string
}

type deletionScan struct {
	candidates   map[string]deletionCandidate // keyed by source_message_id (ROWID)
	deletedChats map[string]bool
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
		rows, err := c.db.QueryContext(ctx, `SELECT COALESCE(guid, '') FROM chat`)
		if err != nil {
			return nil, fmt.Errorf("read live chats: %w", err)
		}
		for rows.Next() {
			var guid string
			if err := rows.Scan(&guid); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("read live chats: %w", err)
			}
			delete(chats, guid)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, fmt.Errorf("read live chats: %w", err)
		}
	}
	d := &deletionScan{
		candidates:   make(map[string]deletionCandidate),
		deletedChats: chats,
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
			switch {
			case messages[guid]:
				d.candidates[item.SourceMessageID] = deletionCandidate{guid: guid}
			case chats[chatGUID]:
				d.candidates[item.SourceMessageID] = deletionCandidate{guid: guid, chatGUID: chatGUID}
			}
		}
		after = page[len(page)-1].MessageID
	}
}

func (d *deletionScan) observeLive(id string, msg *messageRow) {
	// Older archived rows may have a chat GUID but no message GUID.
	delete(d.candidates, id)
	if msg.GUID != "" {
		d.liveMessages[msg.GUID] = true
	}
}

func (d *deletionScan) apply(ctx context.Context, s *store.Store, sourceID int64) error {
	ids := make([]string, 0, len(d.candidates))
	for id := range d.candidates {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		candidate := d.candidates[id]
		if d.liveMessages[candidate.guid] || candidate.chatGUID != "" && !d.deletedChats[candidate.chatGUID] {
			continue
		}
		if err := s.MarkMessageDeletedContext(ctx, sourceID, id); err != nil {
			return fmt.Errorf("mark iMessage %s deleted: %w", id, err)
		}
	}
	return nil
}
