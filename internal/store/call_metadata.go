package store

import (
	"database/sql"
	"fmt"
	"strings"
)

// Call records whose importers store how long an answered call stayed
// connected, so person tiers can count calls as contact.
const (
	MessageTypeSynctechCall    = "synctech_sms_call"
	MessageTypeGoogleVoiceCall = "google_voice_call"
	// CallConnectedSecondsKey is the messages.metadata key for how long an
	// answered call stayed connected. Missed, rejected, and voicemail calls
	// never carry it.
	CallConnectedSecondsKey = "call_connected_seconds"
)

// CallConnectedMetadata is the message metadata for a call that stayed
// connected for seconds, or SQL NULL for a call that never connected.
func CallConnectedMetadata(seconds int) sql.NullString {
	if seconds <= 0 {
		return sql.NullString{}
	}
	return sql.NullString{String: fmt.Sprintf(`{%q:%d}`, CallConnectedSecondsKey, seconds), Valid: true}
}

// callConnectedSecondsSQL reads CallConnectedSecondsKey from m.metadata, or 0.
func (s *Store) callConnectedSecondsSQL() string {
	value := `m.metadata ->> '` + CallConnectedSecondsKey + `'`
	if s.dialect.DriverName() != postgresDriverName {
		value = `CASE WHEN json_valid(m.metadata) THEN m.metadata ->> '` + CallConnectedSecondsKey + `' END`
	}
	return `CAST(COALESCE(` + value + `, '0') AS INTEGER)`
}

const callTypes = `'` + MessageTypeSynctechCall + `','` + MessageTypeGoogleVoiceCall + `'`

const timelineCallTypes = callTypes + `,'google_voice_voicemail'`

// TimelineCall holds only what the archive establishes about a call.
type TimelineCall struct {
	Outcome          string
	ConnectedSeconds int
}

// A NULL result distinguishes other messages from calls with no stored length.
func (s *Store) timelineCallSQL() string {
	return "CASE WHEN m.message_type IN (" + timelineCallTypes + ") THEN " + s.callConnectedSecondsSQL() + " END"
}

func timelineCall(seconds sql.NullInt64, snippet string) *TimelineCall {
	if !seconds.Valid {
		return nil
	}
	n := int(seconds.Int64)
	return &TimelineCall{Outcome: callOutcome(n, snippet), ConnectedSeconds: n}
}

func callOutcome(seconds int, text string) string {
	switch {
	case seconds > 0:
		return "answered"
	case strings.HasPrefix(text, "Call missed,"), strings.HasPrefix(text, "Missed call from"):
		return "missed"
	case strings.HasPrefix(text, "Voicemail from"), strings.HasPrefix(text, "Call voicemail,"), strings.HasPrefix(text, "Call rejected,"), strings.HasPrefix(text, "Call refused,"),
		strings.HasSuffix(text, ", 0 seconds"), strings.HasSuffix(text, "(0s)"):
		return "unanswered"
	default:
		return ""
	}
}
