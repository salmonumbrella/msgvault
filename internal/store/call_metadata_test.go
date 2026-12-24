package store

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCallOutcome(t *testing.T) {
	for _, tc := range []struct {
		text, outcome string
		seconds       int
	}{
		{"Call rejected, 12 seconds", "unanswered", 0},
		{"Call refused, 2 seconds", "unanswered", 0},
		{"Call outgoing, 0 seconds", "unanswered", 0},
		{"Placed call to Alice (0s)", "unanswered", 0},
		{"Call incoming, 1200 seconds", "answered", 1200},
		{"Call outgoing, 1200 seconds", "answered", 1200},
		{"Received call from Alice (20m 0s)", "answered", 1200},
		{"Placed call to Alice (20m 0s)", "answered", 1200},
		{"Received call from Alice", "", 0},
		{"Missed call from Alice (0s)", "missed", 0},
		{"Voicemail from Alice (20s)", "voicemail", 0},
		{"Voicemail from", "voicemail", 0},
		{"Call voicemail, 20 seconds", "voicemail", 0},
	} {
		got := timelineCall(sql.NullInt64{Valid: true}, tc.text)
		assert.Equal(t, &TimelineCall{Outcome: tc.outcome, ConnectedSeconds: tc.seconds}, got, tc.text)
	}
}
