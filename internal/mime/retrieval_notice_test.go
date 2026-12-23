package mime

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsRetrievalNotice(t *testing.T) {
	const subject = "Retrieval using the IMAP4 protocol failed for the following message: 1657"
	for _, tc := range []struct {
		name, headers string
		want          bool
	}{
		{"Exchange", "From: \"Microsoft Exchange Server\"\r\nSubject: " + subject, true},
		{"folded", "From: Exchange\r\nSubject: Retrieval using the IMAP4 protocol failed for the following message:\r\n 42", true},
		{"forward", "Subject: Fwd: " + subject, false},
		{"reply", "Subject: Re: " + subject, false},
		{"quote", "Subject: Example\r\n\r\nSubject: " + subject, false},
		{"sender", "From: user@example.com\r\nSubject: " + subject, false},
		{"identity", "Message-ID: <msg@example.com>\r\nSubject: " + subject, false},
		{"suffix", "Subject: " + subject + " more", false},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, IsRetrievalNotice([]byte(tc.headers+"\r\n\r\n"))) })
	}
}
