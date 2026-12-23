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
		{"forward", "From: Exchange\r\nSubject: Fwd: " + subject, false},
		{"reply", "From: Exchange\r\nSubject: Re: " + subject, false},
		{"quote", "From: Exchange\r\nSubject: Example\r\n\r\nSubject: " + subject, false},
		{"missing From", "Subject: " + subject, false},
		{"empty From", "From: \r\nSubject: " + subject, false},
		{"sender", "From: user@example.com\r\nSubject: " + subject, false},
		{"identity", "From: Exchange\r\nMessage-ID: <msg@example.com>\r\nSubject: " + subject, false},
		{"suffix", "From: Exchange\r\nSubject: " + subject + " more", false},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, IsRetrievalNotice([]byte(tc.headers+"\r\n\r\n"))) })
	}
}
