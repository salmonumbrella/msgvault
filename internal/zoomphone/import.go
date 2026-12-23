package zoomphone

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/apiimport"
	"go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/store"
)

type Summary struct {
	SourceID               int64
	New, Existing, Skipped int
}

type element struct {
	ID           string `json:"call_element_id"`
	Start        string `json:"start_time"`
	Direction    string `json:"direction"`
	Result       string `json:"result"`
	Reason       string `json:"result_reason"`
	Event        string `json:"event"`
	Talk         int    `json:"talk_time"`
	CallerName   string `json:"caller_name"`
	CallerEmail  string `json:"caller_email"`
	CallerNumber string `json:"caller_did_number"`
	CalleeName   string `json:"callee_name"`
	CalleeEmail  string `json:"callee_email"`
	CalleeNumber string `json:"callee_did_number"`
}

func (e element) seconds() int {
	if e.Reason != "" {
		return 0
	}
	switch e.Event {
	case "monitor", "listen", "whisper", "barge", "conference_barge", "takeover":
		return 0
	}
	switch e.Result {
	case "answered", "accepted", "picked_up", "connected":
		return max(0, e.Talk)
	}
	return 0
}

type peer struct {
	id   int64
	key  string
	data store.ParticipantPersistData
}

func (e element) peer(ctx context.Context, st *store.Store) (peer, error) {
	name, email, number := e.CallerName, e.CallerEmail, e.CallerNumber
	if e.Direction == "outbound" {
		name, email, number = e.CalleeName, e.CalleeEmail, e.CalleeNumber
	}
	addr, _ := apiimport.NormalizeEmail("email", email)
	phone, _ := apiimport.NormalizePhone("phone", number)
	p := peer{key: cmp.Or(phone, addr), data: store.ParticipantPersistData{DisplayName: name}}
	if phone != "" {
		id, err := st.PhoneParticipantContext(ctx, phone)
		if err != nil {
			return peer{}, err
		}
		p.id = id
		p.data.PhoneNumber = phone
	}
	if addr == "" {
		return p, nil
	}
	emailID, err := st.EmailParticipantContext(ctx, addr)
	if err != nil {
		return peer{}, err
	}
	if phone == "" {
		p.data.EmailAddress = addr
		p.data.Domain = mime.ExtractDomain(addr)
	}
	// A mail sync can create an unlinked email entry. Only a saved
	// person should take precedence over a matching number.
	if p.id != 0 && emailID != 0 && p.id != emailID {
		person, err := st.PersonForParticipantsContext(ctx, []int64{emailID})
		if err != nil {
			return peer{}, err
		}
		if person != nil {
			p.id = emailID
		}
	}
	p.id = cmp.Or(p.id, emailID)
	return p, nil
}

func (c *Client) Import(ctx context.Context, st *store.Store, owner string, now time.Time) (Summary, error) {
	var summary Summary
	err := c.history(ctx, now, func(raw []jsontext.Value) error {
		calls := make([]element, len(raw))
		ids := make([]string, len(raw))
		for i := range raw {
			if err := json.Unmarshal(raw[i], &calls[i]); err != nil {
				return errors.New("invalid Zoom Phone call element")
			}
			ids[i] = calls[i].ID
		}
		if summary.SourceID == 0 {
			src, err := st.GetOrCreateSourceContext(ctx, "zoom_phone", owner)
			if err != nil {
				return err
			}
			summary.SourceID = src.ID
		}
		existing, err := st.MessageExistsBatchContext(ctx, summary.SourceID, ids)
		if err != nil {
			return err
		}
		for i, e := range calls {
			start, err := apiimport.ParseTimestamp("start_time", e.Start)
			if err != nil || strings.TrimSpace(e.ID) == "" || (e.Direction != "inbound" && e.Direction != "outbound") {
				summary.Skipped++
				continue
			}
			id, err := e.persist(ctx, st, summary.SourceID, owner, start, raw[i])
			if err != nil {
				return err
			}
			if _, ok := existing[e.ID]; ok {
				summary.Existing++
			} else {
				summary.New++
			}
			existing[e.ID] = id
		}
		return nil
	})
	if summary.SourceID == 0 {
		return summary, err
	}
	// Refresh committed calls even after a page failure or cancellation.
	return summary, errors.Join(err, st.RecomputeConversationStatsContext(context.WithoutCancel(ctx), summary.SourceID))
}

func (e element) persist(ctx context.Context, st *store.Store, sourceID int64, owner string, start time.Time, raw []byte) (int64, error) {
	peer, err := e.peer(ctx, st)
	if err != nil {
		return 0, err
	}
	participants := []store.ParticipantPersistData{{EmailAddress: owner, Domain: mime.ExtractDomain(owner)}}
	title := peer.key
	conversation := "peer:" + peer.key
	if peer.key == "" {
		conversation = "call:" + e.ID
		title = "unknown"
	} else if peer.id == 0 {
		participants = append(participants, peer.data)
	}
	if peer.data.DisplayName != "" {
		title = peer.data.DisplayName + " (" + title + ")"
	}
	seconds := e.seconds()
	talk := "no talk time"
	if seconds > 0 {
		talk = (time.Duration(seconds) * time.Second).String() + " talk time"
	}
	result := e.Result
	if e.Reason != "" {
		result += " (" + e.Reason + ")"
	}
	text := sql.NullString{String: fmt.Sprintf("%s call · %s · %s · %s", e.Direction, title, result, talk), Valid: true}
	metadata := store.CallConnectedMetadata(seconds)
	sent := sql.NullTime{Time: start, Valid: true}
	outbound := e.Direction == "outbound"
	return st.PersistMessageWithParticipantsContext(ctx, participants, func(ids []int64) *store.MessagePersistData {
		from, to := ids[1:], ids[:1]
		if peer.id != 0 {
			from = []int64{peer.id}
		}
		if outbound {
			from, to = to, from
		}
		msg := &store.Message{SourceID: sourceID, SourceMessageID: e.ID, MessageType: store.MessageTypeZoomPhoneCall,
			SentAt: sent, ReceivedAt: sent, InternalDate: sent, IsFromMe: outbound, Subject: text, Snippet: text}
		if len(from) > 0 {
			msg.SenderID = sql.NullInt64{Int64: from[0], Valid: true}
		}
		return &store.MessagePersistData{
			Message: msg, Conversation: &store.ConversationPersistData{SourceConversationID: conversation, ConversationType: "direct_chat", Title: title},
			Recipients: []store.RecipientSet{{Type: "from", ParticipantIDs: from}, {Type: "to", ParticipantIDs: to}},
			Metadata:   &metadata, BodyText: text, RawMIME: raw, RawFormat: "zoom_phone_call_json",
			PreserveLabels: true, IndexStoredFTS: true,
		}
	})
}
