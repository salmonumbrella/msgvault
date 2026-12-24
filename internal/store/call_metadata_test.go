package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCallOutcome(t *testing.T) {
	for text, want := range map[string]string{
		"Call rejected, 3 seconds":    "unanswered",
		"Call refused, 2 seconds":     "unanswered",
		"Call voicemail, 10 seconds":  "unanswered",
		"Call outgoing, 0 seconds":    "unanswered",
		"Placed call to Alice (0s)":   "unanswered",
		"Call incoming, 1200 seconds": "",
		"Received call from Alice":    "",
		"Missed call from Alice (0s)": "missed",
	} {
		assert.Equal(t, want, callOutcome(0, text), text)
	}
}
