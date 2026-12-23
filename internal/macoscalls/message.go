package macoscalls

import (
	"fmt"
	"math"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/apiimport"
	"go.kenn.io/msgvault/internal/messageimport"
	"go.kenn.io/msgvault/internal/sqliteutil"
	"go.kenn.io/msgvault/internal/store"
)

func number(v any) (float64, bool) {
	if i, ok := v.(int64); ok {
		return float64(i), true
	}
	f, ok := v.(float64)
	return f, ok
}

func message(row map[string]any, email string) (messageimport.Request, string) {
	var req messageimport.Request
	id, _ := row["ZUNIQUE_ID"].(string)
	date, ok := number(row["ZDATE"])
	// Keep the timestamp in the four-digit year range accepted by the API.
	if !ok || date < -63113904000 || date >= 252423993600 {
		return req, "ZDATE"
	}
	duration, known := number(row["ZDURATION"])
	if row["ZDURATION"] != nil && (!known || duration < 0 || duration > math.MaxInt32) {
		return req, "ZDURATION"
	}
	address, _ := row["ZADDRESS"].(string)
	address = strings.TrimSpace(address)
	name, _ := row["ZNAME"].(string)
	peer := messageimport.MessageImportSender{Name: name}
	missingAddress := address == ""
	if phone, err := apiimport.NormalizePhone("address", address); err == nil {
		address, peer.Phone = phone, phone
	} else if mail, err := apiimport.NormalizeEmail("address", address); err == nil {
		address, peer.Email = mail, mail
	} else if address != "" {
		peer.ID = address
	} else {
		address = "unknown:" + strings.TrimSpace(id)
		peer.ID = address
		if strings.TrimSpace(name) == "" {
			peer.Name = "Unknown caller"
		}
	}
	account := messageimport.MessageImportSender{Email: email}
	req.Source = messageimport.MessageImportSource{Identifier: "macos-calls:" + email, AccountEmail: email}
	m := &req.Message
	m.ExternalID = id
	m.MessageType = store.MessageTypeMacOSCall
	m.Conversation.ExternalID = "calls:" + address
	m.SentAt = sqliteutil.AppleTime(date).Format(time.RFC3339Nano)
	m.Metadata = row
	kind := "call"
	callType, _ := number(row["ZCALLTYPE"])
	switch callType {
	case 1:
		kind = "phone call"
	case 8:
		kind = "FaceTime video call"
	case 16:
		kind = "FaceTime audio call"
	}
	originated, directed := number(row["ZORIGINATED"])
	answered, hasAnswer := number(row["ZANSWERED"])
	switch {
	case directed && originated == 1:
		m.Title = "Outgoing " + kind
		m.Sender = account
		m.Recipients = []messageimport.MessageImportSender{peer}
	case directed && originated == 0:
		m.Sender = peer
		m.Title = "Incoming " + kind
		m.Recipients = []messageimport.MessageImportSender{account}
		if hasAnswer && answered == 0 && duration == 0 {
			m.Title += " (Not answered)"
		}
	default:
		m.Sender = messageimport.MessageImportSender{ID: "unknown", Name: "Unknown caller"}
		if missingAddress {
			m.Sender.ID = peer.ID
		}
		m.Title = kind + " (direction unknown)"
	}
	if known {
		m.BodyText = fmt.Sprintf("Duration: %g seconds", duration)
	}
	if duration >= 1 && directed && (originated == 1 || (originated == 0 && answered == 1)) {
		m.CallConnectedSeconds = new(int32(duration))
	}

	normalized, err := req.Normalize()
	if err != nil {
		detail, ok := apiimport.ValidationDetail(err)
		if !ok {
			return req, "message"
		}
		field, _, _ := strings.Cut(detail, " ")
		return req, field
	}
	return messageimport.Request{Source: normalized.Source, Message: normalized.Message}, ""
}
