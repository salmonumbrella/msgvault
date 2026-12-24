package telegram

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/export"
	"go.kenn.io/msgvault/internal/imazingcsv"
)

const resultFile = "result.json"

var ErrNoOwner = errors.New("telegram: export does not identify the exporting user; pass --me <numeric-id>, unless the export has no chat IDs and is too old to import")
var errLocalDate = errors.New("check --timezone is the zone where the export was made")
var peerID = regexp.MustCompile(`^(user|chat|channel)[0-9]+$`)

// ExportReader makes two passes. It holds one chat in memory, plus any
// waiting for the rest of the export to show their layout.
type ExportReader struct {
	location   *time.Location
	file       *os.File
	ownerID    int64
	ownerName  string
	digest     string
	single     bool
	containers map[string]int64
}

func OpenExport(ctx context.Context, root string) (*ExportReader, error) {
	f, err := os.Open(filepath.Join(root, resultFile))
	if err != nil {
		return nil, fmt.Errorf("telegram: open result.json: %w", err)
	}
	r := &ExportReader{file: f, containers: map[string]int64{}}
	h := sha256.New()
	dec := jsontext.NewDecoder(&export.ContextReader{Context: ctx, Reader: io.TeeReader(f, h)})
	err = readObject(dec, func(key string, dec *jsontext.Decoder) error {
		if key == "personal_information" {
			var info struct {
				ID    int64  `json:"user_id"`
				First string `json:"first_name"`
				Last  string `json:"last_name"`
			}
			if err := json.UnmarshalDecode(dec, &info); err != nil {
				return err
			}
			r.ownerID, r.ownerName = info.ID, strings.TrimSpace(info.First+" "+info.Last)
			return nil
		}
		if key == "chats" || key == "left_chats" {
			token, err := dec.ReadToken()
			if err != nil {
				return err
			}
			if token.Kind() != '{' {
				return fmt.Errorf("%s must be an object", key)
			}
			r.containers[key] = dec.InputOffset() - 1
			return readObjectContents(dec, func(_ string, dec *jsontext.Decoder) error { return dec.SkipValue() })
		}
		if key == "id" || key == "messages" {
			r.single = true
		}
		return dec.SkipValue()
	})
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("telegram: read export: %w", err)
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		_ = f.Close()
		if err == nil {
			err = errors.New("trailing content after root object")
		}
		return nil, fmt.Errorf("telegram: trailing content: %w", err)
	}
	r.digest = hex.EncodeToString(h.Sum(nil))
	return r, nil
}

func (r *ExportReader) Close() error      { return r.file.Close() }
func (r *ExportReader) OwnerID() int64    { return r.ownerID }
func (r *ExportReader) OwnerName() string { return r.ownerName }
func (r *ExportReader) Digest() string    { return r.digest }

// Chats visits chats.list, then left_chats.list, or the single-chat root.
// Large-ID personal chats that don't show their layout come last, so another
// chat can settle whether their IDs are packed.
func (r *ExportReader) Chats(ctx context.Context, visit func(*Chat) error) error {
	var held []*Chat
	packed := false
	err := r.readChats(ctx, func(chat *Chat) error {
		numeric, known := chat.hasNumericPeers()
		packed = packed || numeric && chat.PeerKey() != ""
		if !known && chat.ID>>32 == 1 && chatTypes[chat.Type].prefix == "user" {
			held = append(held, chat)
			return nil
		}
		return r.finishChat(ctx, chat, numeric, visit)
	})
	if err != nil {
		return err
	}
	for _, chat := range held {
		if err := r.finishChat(ctx, chat, packed, visit); err != nil {
			return err
		}
	}
	return nil
}

func (r *ExportReader) readChats(ctx context.Context, visit func(*Chat) error) error {
	if _, err := r.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if r.single {
		return r.decodeChat(jsontext.NewDecoder(&export.ContextReader{Context: ctx, Reader: r.file}), visit)
	}
	for _, key := range []string{"chats", "left_chats"} {
		offset, ok := r.containers[key]
		if !ok {
			continue
		}
		if _, err := r.file.Seek(offset, io.SeekStart); err != nil {
			return err
		}
		err := readObject(jsontext.NewDecoder(&export.ContextReader{Context: ctx, Reader: r.file}), func(name string, dec *jsontext.Decoder) error {
			if name != "list" {
				return dec.SkipValue()
			}
			token, err := dec.ReadToken()
			if err != nil {
				return err
			}
			if token.Kind() != '[' {
				return fmt.Errorf("%s.list must be an array", key)
			}
			for dec.PeekKind() != ']' {
				if err := r.decodeChat(dec, visit); err != nil {
					return err
				}
			}
			_, err = dec.ReadToken()
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func readObject(dec *jsontext.Decoder, field func(string, *jsontext.Decoder) error) error {
	token, err := dec.ReadToken()
	if err != nil {
		return err
	}
	if token.Kind() != '{' {
		return errors.New("expected JSON object")
	}
	return readObjectContents(dec, field)
}

func readObjectContents(dec *jsontext.Decoder, field func(string, *jsontext.Decoder) error) error {
	for dec.PeekKind() != '}' {
		key, err := dec.ReadToken()
		if err != nil {
			return err
		}
		if err := field(key.String(), dec); err != nil {
			return err
		}
	}
	_, err := dec.ReadToken()
	return err
}

func (r *ExportReader) decodeChat(dec *jsontext.Decoder, visit func(*Chat) error) error {
	var chat Chat
	if err := json.UnmarshalDecode(dec, &chat); err != nil {
		return fmt.Errorf("telegram: decode chat: %w", err)
	}
	if chat.ID <= 0 {
		return fmt.Errorf("telegram: chat %q has no valid chat ID; exports without chat IDs are too old to import", chat.Name)
	}
	return visit(&chat)
}

func (r *ExportReader) finishChat(ctx context.Context, chat *Chat, numeric bool, visit func(*Chat) error) error {
	if chat.PeerKey() != "" {
		originalID := chat.ID
		if numeric && (chat.ID>>32 == 1 || chat.ID>>32 == 2) {
			chat.ID &= 0xffffffff
		}
		for i := range chat.Messages {
			m := &chat.Messages[i]
			if err := ctx.Err(); err != nil {
				return err
			}
			if !m.isMessage() {
				continue
			}
			if err := chat.validateMessage(m, originalID, r.location); err != nil {
				return fmt.Errorf("telegram: chat %q (%s) message %d: %w", chat.Name, chat.PeerKey(), m.ID, err)
			}
		}
	}
	return visit(chat)
}

// Before Desktop switched to string peers, chat IDs packed the peer kind
// above bit 31. Modern bare IDs can be just as large.
func (c *Chat) hasNumericPeers() (numeric, known bool) {
	for i := range c.Messages {
		m := &c.Messages[i]
		if m.numericFrom != 0 || m.numericReply != 0 {
			return true, true
		}
		if m.FromID != "" || m.ReplyToPeerID != "" || m.DateUnixtime != "" {
			return false, true
		}
	}
	// Only user IDs currently reach this range without a packed peer kind.
	return chatTypes[c.Type].prefix != "user" && c.ID>>32 == 2, false
}

func (c *Chat) numericPeer(id, originalID int64) (string, error) {
	bare := id & 0xffffffff
	if bare != 0 {
		switch id >> 32 {
		case 0, 1:
			return "user" + strconv.FormatInt(bare, 10), nil
		case 2:
			if id == originalID {
				return c.PeerKey(), nil
			}
			// External channel posts and replies don't identify a basic group.
			return "channel" + strconv.FormatInt(bare, 10), nil
		}
	}
	return "", fmt.Errorf("invalid numeric peer id %d", id)
}

func (c *Chat) validateMessage(m *Message, originalID int64, loc *time.Location) error {
	if m.ID == 0 {
		return errors.New("id must be nonzero")
	}
	if err := m.parseDates(loc); err != nil {
		return err
	}
	for _, id := range []string{m.FromID, m.ReplyToPeerID} {
		if id != "" && !peerID.MatchString(id) {
			return fmt.Errorf("invalid peer id %q", id)
		}
	}
	var err error
	if m.numericFrom != 0 {
		m.FromID, err = c.numericPeer(m.numericFrom, originalID)
		if err != nil {
			return err
		}
	}
	if m.numericReply != 0 {
		m.ReplyToPeerID, err = c.numericPeer(m.numericReply, originalID)
		if err != nil {
			return err
		}
	}
	if len(m.TextEntities) > 0 {
		m.Text = joinEntities(m.TextEntities)
		return nil
	}
	m.Text, err = decodeText(m.RawText)
	return err
}

func (m *Message) parseDates(loc *time.Location) error {
	var err error
	if m.DateUnixtime != "" {
		unix, err := strconv.ParseInt(m.DateUnixtime, 10, 64)
		if err != nil {
			return fmt.Errorf("date_unixtime must be an integer: %w", err)
		}
		m.SentAt = time.Unix(unix, 0).UTC()
		return nil
	}
	if loc == nil {
		return errors.New("date has no time zone; pass --timezone with the zone where the export was made, such as Europe/Berlin")
	}
	m.SentAt, err = parseLocalDate(m.Date, loc)
	if err != nil {
		return fmt.Errorf("date: %w", err)
	}
	if m.Edited != "" && m.EditedUnixtime == "" {
		edited, err := parseLocalDate(m.Edited, loc)
		if err != nil {
			return fmt.Errorf("edited: %w", err)
		}
		if edited.Year() <= 1970 {
			// Early exports marked unedited messages with the epoch in the
			// exporter's local zone, which may differ from the import zone.
			m.Edited = ""
		} else {
			m.EditedUnixtime = strconv.FormatInt(edited.Unix(), 10)
		}
	}
	return nil
}

func parseLocalDate(value string, loc *time.Location) (time.Time, error) {
	parsed, err := imazingcsv.ParseWallTime(strings.Replace(value, "T", " ", 1), loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w; %w", err, errLocalDate)
	}
	return parsed, nil
}

func joinEntities(entities []textEntity) string {
	var text strings.Builder
	for _, entity := range entities {
		text.WriteString(entity.String())
	}
	return text.String()
}

// decodeText reads a plain string, or the legacy array of strings and entity objects.
func decodeText(raw jsontext.Value) (string, error) {
	errText := errors.New("text must be a string when text_entities is empty")
	switch raw.Kind() {
	case 0:
		return "", nil
	case '"':
		var text string
		return text, json.Unmarshal(raw, &text)
	case '[':
		var parts []jsontext.Value
		if err := json.Unmarshal(raw, &parts); err != nil {
			return "", errText
		}
		entities := make([]textEntity, len(parts))
		for i, part := range parts {
			if part.Kind() == '"' {
				part = jsontext.Value(`{"text":` + string(part) + `}`)
			}
			if err := json.Unmarshal(part, &entities[i]); err != nil {
				return "", errText
			}
		}
		return joinEntities(entities), nil
	default:
		return "", errText
	}
}
