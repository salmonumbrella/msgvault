package discord

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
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
		if item.Type != "Call" {
			return nil
		}
		m = Message{
			ID: item.ID, Type: 3, Timestamp: item.Timestamp,
			Author: User{ID: item.Author.ID, Username: item.Author.Name, GlobalName: item.Author.Nickname},
			Call:   &Call{EndedTimestamp: item.Ended}, Raw: raw.Clone(),
		}
	} else {
		if err := json.Unmarshal(raw, &m); err != nil {
			return err
		}
		for _, u := range m.Mentions {
			if name := userDisplayName(u); name != "" && f.names[u.ID] == "" {
				f.names[u.ID] = name
			}
		}
	}
	if name := userDisplayName(m.Author); name != "" {
		f.names[m.Author.ID] = name
	}
	if systemMessageTypeName(m.Type) == "call" {
		f.calls = append(f.calls, m)
	}
	return nil
}

// Stream arrays, retaining only calls. Exporters may put channel after messages.
func (f *callFile) read(ctx context.Context, file *os.File) error {
	dec := jsontext.NewDecoder(file)
	array := func(exporter bool) error {
		tok, err := dec.ReadToken()
		if err != nil {
			return err
		}
		if tok.Kind() != '[' {
			return errors.New("expected Discord messages array")
		}
		for dec.PeekKind() != ']' {
			if err := ctx.Err(); err != nil {
				return err
			}
			raw, err := dec.ReadValue()
			if err != nil {
				return err
			}
			if err = f.readMessage(raw, exporter); err != nil {
				return err
			}
		}
		_, err = dec.ReadToken()
		return err
	}
	switch dec.PeekKind() {
	case '[':
		if err := array(false); err != nil {
			return err
		}
	case '{':
		if _, err := dec.ReadToken(); err != nil {
			return err
		}
		exporter := false
		for dec.PeekKind() != '}' {
			key, err := dec.ReadToken()
			if err != nil {
				return err
			}
			switch key.String() {
			case "messages":
				exporter = true
				err = array(true)
			case "channel":
				err = json.UnmarshalDecode(dec, &f.channel)
			default:
				err = dec.SkipValue()
			}
			if err != nil {
				return err
			}
		}
		if _, err := dec.ReadToken(); err != nil {
			return err
		}
		if !exporter {
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return err
			}
			// Re-read a single native object to preserve its original bytes.
			dec = jsontext.NewDecoder(file)
			raw, err := dec.ReadValue()
			if err != nil {
				return err
			}
			f.channel = nil
			if err := f.readMessage(raw, false); err != nil {
				return err
			}
		} else if f.channel == nil {
			return errors.New("missing Discord export channel")
		}
	default:
		return errors.New("expected Discord JSON message, array or export")
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return errors.New("unexpected data after Discord JSON")
	}
	return nil
}

// ImportCalls validates all supplied calls before starting a sync. Native
// messages carry roster evidence that DiscordChatExporter omits.
func ImportCalls(ctx context.Context, st *store.Store, me, path string) (summary CallSummary, retErr error) {
	if _, err := snowflakePathValue("--me", me); err != nil {
		return summary, err
	}
	file, err := os.Open(path)
	if err != nil {
		return summary, err
	}
	defer file.Close()
	f := callFile{names: make(map[string]string)}
	if err := f.read(ctx, file); err != nil || len(f.calls) == 0 {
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
	existing, err := st.StoredMessagesContext(ctx, source.ID, "discord_json", ids)
	if err != nil {
		return summary, err
	}
	for i := range f.calls {
		m := &f.calls[i]
		prior, found := existing[m.ID]
		summary.MessagesProcessed++
		if f.channel != nil && len(prior.Raw) > 0 {
			summary.KeptNative++
			continue
		}
		if err := f.persist(ctx, st, source.ID, me, m); err != nil {
			return summary, fmt.Errorf("persist Discord call %s: %w", m.ID, err)
		}
		if found {
			summary.MessagesUpdated++
		} else {
			summary.MessagesAdded++
		}
		existing[m.ID] = store.StoredMessage{}
	}
	return summary, nil
}

func (f *callFile) persist(ctx context.Context, st *store.Store, sourceID int64, me string, m *Message) error {
	format := "discord_json"
	var cid int64
	var err error
	if f.channel == nil {
		// Native messages omit the channel type. Keep any existing DM classification.
		cid, _, err = st.LookupConversationIDContext(ctx, sourceID, m.ChannelID)
		if err != nil {
			return err
		}
	} else {
		format = "discord_chat_exporter_json"
	}
	if cid == 0 {
		kind, title := packageConversation(f.channel)
		cid, err = st.EnsureConversationWithTypeContext(ctx, sourceID, m.ChannelID, kind, title)
		if err != nil {
			return err
		}
	}
	sender, err := resolvePackageParticipant(ctx, st, cid, m.Author.ID, userDisplayName(m.Author))
	if err != nil {
		return err
	}
	body := renderSystemMessage(m, "")
	var to []int64
	if m.Call != nil {
		var joined []string
		for _, id := range m.Call.Participants {
			name := f.names[id]
			if name == "" {
				name = id
			}
			joined = append(joined, name)
			if id != m.Author.ID {
				pid, err := resolvePackageParticipant(ctx, st, cid, id, f.names[id])
				if err != nil {
					return err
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
	if m.Timestamp.IsZero() {
		m.Timestamp, _ = TimestampFromSnowflake(m.ID)
	}
	_, err = st.PersistMessageContext(ctx, &store.MessagePersistData{
		Message: &store.Message{SourceID: sourceID, ConversationID: cid, SourceMessageID: m.ID, MessageType: "discord_call",
			SenderID: sql.NullInt64{Int64: sender, Valid: true}, IsFromMe: m.Author.ID == me, SentAt: sql.NullTime{Time: m.Timestamp, Valid: true},
			Snippet: sql.NullString{String: textutil.PrefixRunes(body, 200), Valid: true}, SizeEstimate: int64(len(body))},
		BodyText: sql.NullString{String: body, Valid: true}, RawMIME: m.Raw, RawFormat: format,
		Recipients: []store.RecipientSet{{Type: "from", ParticipantIDs: []int64{sender}}, {Type: "to", ParticipantIDs: to}},
		FTS:        &store.FTSDoc{Body: body}, PreserveLabels: true,
	})
	return err
}
