package fbmessenger

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/store"
)

func messageStamp(sentAt time.Time) int64 {
	if sentAt.IsZero() {
		return 0
	}
	return sentAt.UnixMilli()
}

type archivedMessage struct {
	sent                    time.Time
	sender                  string
	blank, marked, reserved bool
}

// Read keys and unsend evidence in one pass. Only Messenger JSON needs
// the original from name (different names can share a participant slug).
func readMessageKeys(ctx context.Context, st *store.Store, sourceID, convID int64, withSender bool) (map[string]archivedMessage, error) {
	query := `SELECT source_message_id, sent_at, '', FALSE, FALSE FROM messages
		WHERE source_id = ? AND conversation_id = ?`
	if withSender {
		query = `SELECT m.source_message_id, m.sent_at, COALESCE(mr.display_name, ''),
			COALESCE(m.snippet, '') = '' AND COALESCE(m.attachment_count, 0) = 0,
			m.deleted_from_source_at IS NOT NULL
			FROM messages m LEFT JOIN message_recipients mr ON mr.message_id = m.id AND mr.recipient_type = 'from'
			WHERE m.source_id = ? AND m.conversation_id = ?`
	}
	rows, err := st.DB().QueryContext(ctx, st.Rebind(query), sourceID, convID)
	if err != nil {
		return nil, fmt.Errorf("find message keys: %w", err)
	}
	defer func() { _ = rows.Close() }()
	stored := make(map[string]archivedMessage)
	for rows.Next() {
		var key string
		var sent sql.NullTime
		var row archivedMessage
		if err := rows.Scan(&key, &sent, &row.sender, &row.blank, &row.marked); err != nil {
			return nil, fmt.Errorf("scan message key: %w", err)
		}
		row.sent = sent.Time
		row.reserved = row.marked
		if prior, ok := stored[key]; ok && prior.sender != row.sender {
			// Conflicting from names cannot identify an owner.
			row.sender, row.reserved = "", true
		}
		stored[key] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read message keys: %w", err)
	}
	return stored, nil
}

// Reserve every plausible match, even when the evidence is too ambiguous
// to mark a row. Otherwise an upsert could make a replay look unambiguous.
func matchUnsent(stored map[string]archivedMessage, prefix string, thread *Thread) []string {
	type identity struct {
		sender string
		stamp  int64
	}
	candidates := make(map[identity][]string, len(thread.Unsent))
	for _, m := range thread.Unsent {
		if strings.TrimSpace(m.SenderName) != "" && !m.SentAt.IsZero() {
			candidates[identity{m.SenderName, messageStamp(m.SentAt)}] = nil
		}
	}
	live := make(map[identity]bool)
	anon := make(map[int64]bool)
	for _, m := range thread.Messages {
		stamp := messageStamp(m.SentAt)
		live[identity{m.SenderName, stamp}] = true
		if m.SenderName == "" {
			anon[stamp] = true
		}
	}
	for key, row := range stored {
		id := identity{row.sender, messageStamp(row.sent)}
		matches, ok := candidates[id]
		if !ok || live[id] || anon[id.stamp] || row.blank || !strings.HasPrefix(key, prefix) || strings.HasPrefix(key, prefix+"html_") {
			continue
		}
		row.reserved = true
		stored[key] = row
		candidates[id] = append(matches, key)
	}
	var mark []string
	for id, keys := range candidates {
		if len(keys) != 1 || stored[keys[0]].marked {
			continue
		}
		// Legacy positional keys may be HTML, whose times have second
		// precision. They still count toward ambiguity above.
		suffix := strings.TrimPrefix(keys[0], prefix)
		_, err := strconv.ParseUint(suffix, 10, 64)
		if strings.HasPrefix(suffix, "c") || (err == nil && id.stamp%1000 != 0) {
			mark = append(mark, keys[0])
		}
	}
	slices.Sort(mark)
	return mark
}

func (row archivedMessage) accepts(sender string) bool {
	if row.reserved {
		return row.sender != "" && row.sender == sender
	}
	return row.sender == "" || sender == "" || row.sender == sender
}

// assignMessageKeys keeps positional keys from an unchanged older export and
// assigns content keys to new messages. A shortened group of identical keys
// cannot identify its surviving row, so its existing details are left alone.
func assignMessageKeys(stored map[string]archivedMessage, prefix, format string, messages []Message) ([]string, []bool) {
	keys := make([]string, len(messages))
	bases := make([]string, len(messages))
	next := make(map[string]int)
	existing := make(map[string][]int)
	for key := range stored {
		i := strings.LastIndexByte(key, '-')
		if i < 0 {
			continue
		}
		ordinal, err := strconv.Atoi(key[i+1:])
		if err == nil && ordinal >= 0 && strconv.Itoa(ordinal) == key[i+1:] {
			existing[key[:i+1]] = append(existing[key[:i+1]], ordinal)
		}
	}
	for base := range existing {
		slices.Sort(existing[base])
	}
	used := make(map[string]bool)
	live := make(map[string]int)
	offset := 0
	for i, m := range messages {
		var identity strings.Builder
		identity.WriteString(m.IdentityBody)
		for _, att := range m.Attachments {
			uri := att.URI
			if uri == "" {
				uri = att.Filename
			}
			identity.WriteByte(0)
			identity.WriteString(path.Clean(filepath.ToSlash(uri)))
		}
		digest := sha256.Sum256([]byte(identity.String()))
		family := ""
		if format == "html" {
			family = "html_"
		}
		base := fmt.Sprintf("%s%sc%d-%x-", prefix, family, messageStamp(m.SentAt), digest[:6])
		bases[i] = base
		// Reclaim an existing identity before filling a gap left by GC.
		for _, ordinal := range existing[base] {
			key := base + strconv.Itoa(ordinal)
			if !used[key] && stored[key].accepts(m.SenderName) {
				keys[i] = key
				break
			}
		}
		for keys[i] == "" {
			key := base + strconv.Itoa(next[base])
			next[base]++
			if _, exists := stored[key]; !exists && !used[key] {
				keys[i] = key
			}
		}
		used[keys[i]] = true
		// Older E2EE imports numbered only live messages. Skip an unsent
		// position only if the archive actually contains it.
		for {
			legacy := prefix + strconv.Itoa(m.Index+offset)
			row, ok := stored[legacy]
			if ok && row.sent.Equal(m.SentAt) && row.accepts(m.SenderName) {
				keys[i] = legacy
				break
			}
			if format != "e2ee_json" || !row.reserved {
				break
			}
			offset++
		}
		if !stored[keys[i]].reserved {
			live[base]++
		}
	}
	return keys, preserveMessages(stored, prefix, messages, keys, bases, live)
}

// Reserved rows are accounted for separately from live duplicates,
// regardless of whether their ordinal precedes or follows the survivor.
func preserveMessages(stored map[string]archivedMessage, prefix string, messages []Message, keys, bases []string, live map[string]int) []bool {
	storedCounts := make(map[string]int)
	legacyCounts := make(map[int64]int)
	incomingCounts := make(map[int64]int)
	for _, m := range messages {
		incomingCounts[messageStamp(m.SentAt)]++
	}
	for key, row := range stored {
		if row.reserved {
			continue
		}
		base, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		if _, err := strconv.Atoi(base); err == nil {
			legacyCounts[messageStamp(row.sent)]++
			continue
		}
		if i := strings.LastIndexByte(key, '-'); i >= 0 {
			if _, err := strconv.Atoi(key[i+1:]); err == nil {
				storedCounts[key[:i+1]]++
			}
		}
	}
	preserve := make([]bool, len(messages))
	for i, key := range keys {
		row, exists := stored[key]
		preserve[i] = row.reserved || (exists && storedCounts[bases[i]] > live[bases[i]])
		// Positional keys cannot distinguish senderless rows at the same time.
		if exists && messages[i].SenderName == "" && !strings.HasPrefix(key, bases[i]) {
			stamp := messageStamp(messages[i].SentAt)
			preserve[i] = preserve[i] || legacyCounts[stamp] > incomingCounts[stamp]
		}
	}
	return preserve
}
