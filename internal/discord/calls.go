package discord

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textutil"
)

// CallSummary counts committed writes and exports skipped in favor of native calls.
type CallSummary struct {
	PackageSummary
	KeptNative int64
}

type callFile struct {
	calls   []Message
	names   map[string]string
	channel map[string]jsontext.Value
}

func (f *callFile) readMessage(raw jsontext.Value, exporter bool) error {
	var m Message
	if exporter {
		var item struct {
			Type   string `json:"type"`
			ID     string `json:"id"`
			Author struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				Nickname string `json:"nickname"`
			} `json:"author"`
			Timestamp time.Time  `json:"timestamp"`
			Ended     *time.Time `json:"callEndedTimestamp"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			return err
		}
		author := User{ID: item.Author.ID, Username: item.Author.Name, GlobalName: item.Author.Nickname}
		if _, err := snowflakePathValue("author ID", author.ID); err != nil {
			return err
		}
		f.names[author.ID] = userDisplayName(author)
		if item.Type != "Call" {
			return nil
		}
		m = Message{
			ID: item.ID, Type: 3, Timestamp: item.Timestamp,
			Author: author,
			Call:   &Call{EndedTimestamp: item.Ended}, Raw: raw,
		}
	} else {
		if err := json.Unmarshal(raw, &m); err != nil {
			return err
		}
		if m.ID == "" || m.ChannelID == "" || m.Author.ID == "" {
			return errors.New("expected Discord message with id, channel_id and author.id")
		}
	}
	if systemMessageTypeName(m.Type) == "call" {
		f.calls = append(f.calls, m)
	}
	return nil
}

func (f *callFile) read(ctx context.Context, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	data = bytes.TrimSpace(data)
	var file struct {
		Channel  map[string]jsontext.Value `json:"channel"`
		Messages []jsontext.Value          `json:"messages"`
	}
	if bytes.HasPrefix(data, []byte("[")) {
		if err := json.Unmarshal(data, &file.Messages); err != nil {
			return err
		}
	} else {
		if err := json.Unmarshal(data, &file); err != nil {
			return err
		}
		if file.Messages == nil {
			return f.readMessage(data, false)
		}
		if file.Channel == nil {
			return errors.New("missing Discord export channel")
		}
		f.channel = file.Channel
	}
	for _, raw := range file.Messages {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := f.readMessage(raw, f.channel != nil); err != nil {
			return err
		}
	}
	return nil
}

// ImportCalls validates all supplied calls before starting a sync. Native
// messages carry roster evidence that DiscordChatExporter omits.
func ImportCalls(ctx context.Context, st *store.Store, me, path string) (summary CallSummary, retErr error) {
	if _, err := snowflakePathValue("--me", me); err != nil {
		return summary, err
	}
	f := callFile{names: make(map[string]string)}
	if err := f.read(ctx, path); err != nil || len(f.calls) == 0 {
		return summary, err
	}
	ids := make([]string, len(f.calls))
	for i := range f.calls {
		m := &f.calls[i]
		if f.channel != nil {
			m.ChannelID = packageScalarID(f.channel["id"])
		}
		ids[i] = m.ID
		for name, id := range map[string]string{"message ID": m.ID, "channel ID": m.ChannelID, "author ID": m.Author.ID} {
			if _, err := snowflakePathValue(name, id); err != nil {
				return summary, err
			}
		}
		if m.Call != nil {
			for _, id := range m.Call.Participants {
				if _, err := snowflakePathValue("participant ID", id); err != nil {
					return summary, err
				}
			}
		}
	}
	source, err := st.GetOrCreateSourceContext(ctx, "discord_package", me)
	if err != nil {
		return summary, err
	}
	summary.SourceID = source.ID
	syncID, err := st.StartSyncContext(ctx, source.ID, "import-discord-calls")
	if err != nil {
		return summary, err
	}
	st = st.ScopedToSync(source.ID, syncID)
	defer func() { retErr = finishPackageSync(ctx, st, syncID, &summary.PackageSummary, retErr) }()
	existing, err := st.StoredMessagesContext(ctx, source.ID, discordRawFormat, ids)
	if err != nil {
		return summary, err
	}
	var peer string
	var cid int64
	if f.channel != nil {
		kind, title := packageConversation(f.channel)
		cid, err = st.EnsureConversationWithTypeContext(ctx, source.ID, f.calls[0].ChannelID, kind, title)
		if err != nil {
			return summary, err
		}
		delete(f.names, me)
		if kind == "direct_chat" && len(f.names) == 1 {
			for peer = range f.names {
				break
			}
		}
	}
	for i := range f.calls {
		m := &f.calls[i]
		prior, found := existing[m.ID]
		summary.MessagesProcessed++
		id := prior.ID
		if f.channel != nil && len(prior.Raw) > 0 {
			summary.KeptNative++
		} else {
			id, err = f.persist(ctx, st, source.ID, me, m)
			if err != nil {
				return summary, fmt.Errorf("persist Discord call %s: %w", m.ID, err)
			}
			if found {
				summary.MessagesUpdated++
			} else {
				summary.MessagesAdded++
			}
			existing[m.ID] = store.StoredMessage{ID: id}
		}
		if peer != "" && peer != m.Author.ID {
			pid, err := resolvePackageParticipant(ctx, st, cid, peer, f.names[peer])
			if err != nil {
				return summary, err
			}
			if err := st.ReplaceMessageRecipientsContext(ctx, id, "to", []int64{pid}, nil); err != nil {
				return summary, err
			}
		}
	}
	return summary, nil
}

func (f *callFile) persist(ctx context.Context, st *store.Store, sourceID int64, me string, m *Message) (int64, error) {
	format := discordRawFormat
	if f.channel != nil {
		format = "discord_chat_exporter_json"
	}
	cid, _, err := st.LookupConversationIDContext(ctx, sourceID, m.ChannelID)
	if err != nil {
		return 0, err
	}
	if cid == 0 {
		cid, err = st.EnsureConversationWithTypeContext(ctx, sourceID, m.ChannelID, "chat", "")
		if err != nil {
			return 0, err
		}
	}
	sender, err := resolvePackageParticipant(ctx, st, cid, m.Author.ID, userDisplayName(m.Author))
	if err != nil {
		return 0, err
	}
	body := renderSystemMessage(m, "")
	var to []int64
	if m.Call != nil {
		names := make(map[string]string)
		for _, u := range m.Mentions {
			names[u.ID] = userDisplayName(u)
		}
		names[m.Author.ID] = userDisplayName(m.Author)
		var joined []string
		for _, id := range m.Call.Participants {
			name := names[id]
			if name == "" {
				name = id
			}
			joined = append(joined, name)
			if id != m.Author.ID {
				pid, err := resolvePackageParticipant(ctx, st, cid, id, names[id])
				if err != nil {
					return 0, err
				}
				to = append(to, pid)
			}
		}
		if len(joined) > 0 {
			body += "\nJoined: " + strings.Join(joined, ", ")
		}
		if end := m.Call.EndedTimestamp; end != nil {
			body += "\nEnded: " + end.Format(time.RFC3339Nano)
		}
	}
	sets := []store.RecipientSet{{Type: "from", ParticipantIDs: []int64{sender}}}
	if len(to) > 0 {
		sets = append(sets, store.RecipientSet{Type: "to", ParticipantIDs: to})
	}
	return st.PersistMessageContext(ctx, &store.MessagePersistData{
		Message: &store.Message{SourceID: sourceID, ConversationID: cid, SourceMessageID: m.ID, MessageType: "discord_call",
			SenderID: sql.NullInt64{Int64: sender, Valid: true}, IsFromMe: m.Author.ID == me, SentAt: sql.NullTime{Time: m.Timestamp, Valid: !m.Timestamp.IsZero()},
			Snippet: sql.NullString{String: textutil.PrefixRunes(body, 200), Valid: true}, SizeEstimate: int64(len(body))},
		BodyText: sql.NullString{String: body, Valid: true}, RawMIME: m.Raw, RawFormat: format,
		Recipients: sets,
		FTS:        &store.FTSDoc{Body: body}, PreserveLabels: true,
	})
}
