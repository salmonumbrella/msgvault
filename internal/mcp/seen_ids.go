package mcp

import (
	"crypto/rand"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/hashicorp/golang-lru/v2/simplelru"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.kenn.io/msgvault/internal/store"
)

type idKind string

const (
	messageID      idKind = "message"
	conversationID idKind = "conversation"
	personID       idKind = "person"
	draftID        idKind = "draft"
	rowKey         idKind = "selection row"
	occurrenceID   idKind = "calendar occurrence"
	providerChatID idKind = "Beeper chat"
	maxSeenIDs            = 2 * maxLimit
)

var lookupTool = map[idKind]string{
	messageID:      ToolGetMessage,
	conversationID: ToolListMessages,
	occurrenceID:   ToolListCalendarEvents,
	personID:       ToolGetPersonProfile,
	draftID:        ToolDraftGet,
	rowKey:         toolExploreDeletionSelection,
}

func providerChat(source, chat string) archiveID {
	return archiveID{providerChatID, source + ":" + chat}
}

type archiveID struct {
	kind  idKind
	value string
}

type idWindow = simplelru.LRU[string, struct{}]

type idHistory struct {
	kinds map[idKind]*idWindow
	limit int
	last  time.Time
}

func (h *idHistory) remember(ids []archiveID) {
	for _, id := range ids {
		w := h.kinds[id.kind]
		if w == nil {
			// Only a non-positive internal capacity is invalid.
			var err error
			w, err = simplelru.NewLRU[string, struct{}](h.limit, nil)
			if err != nil {
				panic(err)
			}
			h.kinds[id.kind] = w
		}
		w.Add(id.value, struct{}{})
	}
}

func (h *idHistory) has(id archiveID) bool {
	return h != nil && h.kinds[id.kind] != nil && h.kinds[id.kind].Contains(id.value)
}

type idSession struct {
	session    *sdkmcp.ServerSession
	token      string
	connection string
}

type seenIDs struct {
	mu        sync.Mutex
	histories map[idSession]*idHistory
	limit     int
	http      bool
	now       func() time.Time
}

func newSeenIDs(http bool) *seenIDs {
	return &seenIDs{limit: maxSeenIDs, http: http, histories: make(map[idSession]*idHistory), now: time.Now}
}

func (s *seenIDs) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.histories = nil
}

// Called under mu. HTTP uses a connection-bound handle, never the
// shared API key. Bound abandoned histories independently of expiration.
func (s *seenIDs) history(key idSession, create bool) (*idHistory, string) {
	now := s.now()
	if s.histories == nil {
		return nil, ""
	}
	if s.http {
		key.session = nil
		for k, h := range s.histories {
			if now.Sub(h.last) >= confirmationChallengeTTL {
				delete(s.histories, k)
			}
		}
	}
	if h := s.histories[key]; h != nil {
		h.last = now
		return h, key.token
	}
	if !create {
		return nil, ""
	}
	if s.http {
		const maxContexts = 32
		if len(s.histories) >= maxContexts {
			var oldest idSession
			for k, h := range s.histories {
				if oldest.token == "" || h.last.Before(s.histories[oldest].last) {
					oldest = k
				}
			}
			delete(s.histories, oldest)
		}
		key.token = rand.Text()
	} else {
		go func() {
			_ = key.session.Wait()
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(s.histories, key)
		}()
	}
	h := &idHistory{limit: s.limit, kinds: make(map[idKind]*idWindow), last: now}
	s.histories[key] = h
	return h, key.token
}

type requestedID struct {
	archiveID

	field string
}

func numericID(raw any) string {
	var n int64
	switch value := raw.(type) {
	case jsontext.Value:
		var err error
		n, err = strconv.ParseInt(string(value), 10, 64)
		if err != nil {
			return ""
		}
	case float64:
		if value <= maxJSONSafeInteger && float64(int64(value)) == value {
			n = int64(value)
		}
	}
	if n <= 0 {
		return ""
	}
	return strconv.FormatInt(n, 10)
}

var guardedFields = []struct {
	name string
	kind idKind
}{
	{toolArgMessageID, messageID}, {"reply_to", messageID}, {"conversation", conversationID}, {"conversation_id", conversationID},
	{toolArgPersonID, personID}, {"source_person_id", personID}, {"target_person_id", personID}, {"survivor_person_id", personID}, {"absorbed_person_id", personID},
	{"left", messageID}, {"right", messageID}, {"draft_id", draftID}, {"question_message_ids", messageID}, {"selection", rowKey}, {"evidence", messageID},
}

func requestedIDs(args map[string]any) ([]requestedID, error) {
	var ids []requestedID
	add := func(kind idKind, field, value string) { ids = append(ids, requestedID{archiveID{kind, value}, field}) }
	for _, f := range guardedFields {
		raw, ok := args[f.name]
		if !ok {
			continue
		}
		switch f.name {
		case "evidence":
			refs, _ := raw.([]any)
			for i, ref := range refs {
				obj, _ := ref.(map[string]any)
				field := fmt.Sprintf("evidence[%d].message_id", i)
				value := numericID(obj[toolArgMessageID])
				if value == "" {
					return nil, fmt.Errorf("%s must be a positive integer", field)
				}
				add(messageID, field, value)
			}
		case "selection":
			selection, _ := raw.(map[string]any)
			for _, field := range []string{"row_keys", "exclusions"} {
				keys, err := stringArrayArg(selection, field)
				if err != nil {
					return nil, err
				}
				for i, k := range keys {
					add(rowKey, fmt.Sprintf("selection.%s[%d]", field, i), k)
				}
			}
		case "question_message_ids":
			values, err := positiveInt64ArrayArg(args, f.name)
			if err != nil {
				return nil, err
			}
			for i, n := range values {
				add(messageID, fmt.Sprintf("%s[%d]", f.name, i), strconv.FormatInt(n, 10))
			}
		case "left", "right":
			value, _ := raw.(string)
			ref, err := store.ParseMeetingLinkRef(value)
			if err != nil {
				return nil, err
			}
			if strings.Contains(value, "@") {
				add(occurrenceID, f.name, value)
			} else {
				add(messageID, f.name, strconv.FormatInt(ref.MessageID, 10))
			}
		case "draft_id":
			value, _ := raw.(string)
			if value == "" {
				return nil, errors.New("draft_id must be nonempty")
			}
			add(draftID, f.name, value)
		default:
			value := numericID(raw)
			if value == "" {
				return nil, fmt.Errorf("%s must be a positive integer", f.name)
			}
			add(f.kind, f.name, value)
		}
	}
	return ids, nil
}

func (c *idCall) checkArguments(args map[string]any) error {
	if id, ok := args["draft_id"].(string); ok {
		if err := validateDraftPosition(id); err != nil {
			return err
		}
	}
	if !c.write {
		return nil
	}
	return c.store.check(c.key, args)
}

func (s *seenIDs) check(key idSession, args map[string]any) error {
	if args["dry_run"] == true || args["validate_only"] == true {
		return nil
	}
	ids, err := requestedIDs(args)
	if err != nil || len(ids) == 0 {
		return err
	}
	distinct := make(map[archiveID]bool)
	counts := make(map[idKind]int)
	for _, id := range ids {
		if !distinct[id.archiveID] {
			distinct[id.archiveID] = true
			counts[id.kind]++
			if counts[id.kind] > s.limit {
				return fmt.Errorf("too many distinct %s IDs (maximum %d). Narrow the search and re-explore smaller explicit batches of intended rows. Keep all exclusions in force. Never split exclusions across all_matching calls", id.kind, s.limit)
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	h, _ := s.history(key, false)
	for _, id := range ids {
		if h.has(id.archiveID) {
			continue
		}
		reason := "was not returned in this session"
		for _, kind := range []idKind{messageID, conversationID, personID, draftID, rowKey} {
			if h.has(archiveID{kind, id.value}) {
				reason = "was returned as a " + string(kind) + " ID"
				break
			}
		}
		lookup := lookupTool[id.kind]
		if id.kind == conversationID {
			lookup += "(conversation_id=" + id.value + ") and use the returned conversation_id"
		}
		hint := ""
		if s.http {
			hint = " Reuse the HTTP connection and pass the returned id_context on each call, including confirmation retries."
		}
		return fmt.Errorf("%s expects a %s ID. %q %s. Call %s in this session first, including for pasted IDs or after reconnecting.%s", id.field, id.kind, id.value, reason, lookup, hint)
	}
	return nil
}

// Reuse immutable schema roots across stateless requests for the SDK cache.
var contextSchemas sync.Map

func addIDContext(d *toolDefinition, writes bool) {
	_, participates := resultIDs[d.name]
	if writes {
		for _, f := range guardedFields {
			if d.inputSchema.Properties[f.name] != nil {
				participates = true
				break
			}
		}
	}
	if !participates {
		return
	}
	if cached, ok := contextSchemas.Load(d.inputSchema); ok {
		d.inputSchema, _ = cached.(*jsonschema.Schema)
		return
	}
	schema := *d.inputSchema
	schema.Properties = maps.Clone(schema.Properties)
	if schema.Properties == nil {
		schema.Properties = make(map[string]*jsonschema.Schema)
	}
	schema.Properties["id_context"] = stringSchema("Opaque handle from a lookup on this HTTP connection. Include on reads, writes and confirmation retries. Discard on reconnect.")
	cached, _ := contextSchemas.LoadOrStore(d.inputSchema, &schema)
	d.inputSchema, _ = cached.(*jsonschema.Schema)
}
