package fbmessenger

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"path"
	"path/filepath"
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

// Messenger unsends have no stable ID or reliable body. Only an exact sender
// and millisecond with one archived match and no live twin can identify a row.
func matchUnsent(ctx context.Context, st *store.Store, sourceID, convID int64, prefix string, thread *Thread) (map[string]bool, error) {
	type identity struct {
		sender string
		stamp  int64
	}
	candidates := make(map[identity]string, len(thread.Unsent))
	for _, m := range thread.Unsent {
		if strings.TrimSpace(m.SenderName) != "" && !m.SentAt.IsZero() {
			candidates[identity{m.SenderName, messageStamp(m.SentAt)}] = ""
		}
	}
	for _, m := range thread.Messages {
		delete(candidates, identity{m.SenderName, messageStamp(m.SentAt)})
	}
	if len(candidates) == 0 {
		return nil, nil
	}

	// Use the original from name. Different names can share a participant slug.
	rows, err := st.DB().QueryContext(ctx, st.Rebind(`
		SELECT m.source_message_id, m.sent_at, mr.display_name
		FROM messages m JOIN message_recipients mr ON mr.message_id = m.id
		WHERE m.source_id = ? AND m.conversation_id = ? AND mr.recipient_type = 'from'`), sourceID, convID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var key string
		var sent sql.NullTime
		var sender sql.NullString
		if err := rows.Scan(&key, &sent, &sender); err != nil {
			return nil, err
		}
		id := identity{sender.String, messageStamp(sent.Time)}
		prior, ok := candidates[id]
		if !ok || !strings.HasPrefix(key, prefix) || strings.HasPrefix(key, prefix+"html_") {
			continue
		}
		if prior != "" && prior != key {
			delete(candidates, id) // Ambiguous, even if one row was already marked.
			continue
		}
		candidates[id] = key
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	keys := make(map[string]bool)
	for _, key := range candidates {
		if key != "" {
			keys[key] = true
		}
	}
	return keys, nil
}

// assignMessageKeys keeps positional keys from an unchanged older export and
// assigns content keys to new messages. A shortened group of identical keys
// cannot identify its surviving row, so its existing details are left alone.
func assignMessageKeys(ctx context.Context, st *store.Store, sourceID, convID int64, prefix, format string, messages []Message, unsent map[string]bool) ([]string, []bool, error) {
	rows, err := st.DB().QueryContext(ctx, st.Rebind(`SELECT source_message_id, sent_at FROM messages WHERE source_id = ? AND conversation_id = ?`), sourceID, convID)
	if err != nil {
		return nil, nil, fmt.Errorf("find message keys: %w", err)
	}
	defer func() { _ = rows.Close() }()
	stored := make(map[string]sql.NullTime)
	for rows.Next() {
		var key string
		var sent sql.NullTime
		if err := rows.Scan(&key, &sent); err != nil {
			return nil, nil, fmt.Errorf("scan message key: %w", err)
		}
		stored[key] = sent
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read message keys: %w", err)
	}
	keys := make([]string, len(messages))
	bases := make([]string, len(messages))
	counts := make(map[string]int)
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
		// Neither key includes the sender. A live message from someone else
		// must not overwrite an archived unsend at the same millisecond.
		for {
			keys[i] = base + strconv.Itoa(counts[base])
			counts[base]++
			if !unsent[keys[i]] {
				break
			}
		}
		legacy := prefix + strconv.Itoa(m.Index)
		if sent, ok := stored[legacy]; ok && !unsent[legacy] && ((!sent.Valid && m.SentAt.IsZero()) || (sent.Valid && sent.Time.Equal(m.SentAt))) {
			keys[i] = legacy
		}
	}
	storedCounts := make(map[string]int)
	legacyCounts := make(map[int64]int)
	incomingCounts := make(map[int64]int)
	for _, m := range messages {
		incomingCounts[messageStamp(m.SentAt)]++
	}
	for key := range stored {
		base, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		if _, err := strconv.Atoi(base); err == nil {
			legacyCounts[messageStamp(stored[key].Time)]++
			continue
		}
		ordinal := ""
		ok = false
		if i := strings.LastIndexByte(base, '-'); i >= 0 {
			base, ordinal, ok = prefix+base[:i+1], base[i+1:], true
		}
		if ok && counts[base] > 0 {
			if _, err := strconv.Atoi(ordinal); err == nil {
				storedCounts[base]++
			}
		}
	}
	preserve := make([]bool, len(messages))
	for i, key := range keys {
		_, exists := stored[key]
		preserve[i] = exists && storedCounts[bases[i]] > counts[bases[i]]
		// Positional keys cannot distinguish senderless rows at the same time.
		if exists && messages[i].SenderName == "" && key == prefix+strconv.Itoa(messages[i].Index) {
			stamp := messageStamp(messages[i].SentAt)
			preserve[i] = preserve[i] || legacyCounts[stamp] > incomingCounts[stamp]
		}
	}
	return keys, preserve, nil
}
