package mime

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsRetrievalNotice(t *testing.T) {
	const subject = "Subject: Retrieval using the IMAP4 protocol failed for the following message: 1657"
	const body = "The server couldn't retrieve the following message:\r\nSubject: Example\r\n" +
		"You can also contact the sender to find out what the message says."
	for _, tc := range []struct {
		name, headers, body string
		want                bool
	}{
		{"Exchange", "From: \"Microsoft Exchange Server\"\r\n" + subject, body, true},
		{"other name", "From: Mail Service\r\n" + subject, body, true},
		{"folded", "From: Exchange\r\nSubject: Retrieval using the IMAP4 protocol failed for the following message:\r\n 42", body, true},
		{"missing From", subject, body, true},
		{"empty From", "From: \r\n" + subject, body, true},
		{"decoded", "Content-Transfer-Encoding: quoted-printable\r\n" + subject,
			"\r\n  The server couldn=27t retrieve the following message:\r\n" +
				"You can also con=\r\ntact the sender to find out what the mes=\r\nsage says.", true},
		{"draft", "From: Support:;\r\n" + subject, "> " + body, false},
		{"no sender draft", subject, "See below\r\n" + body, false},
		{"commentary after quotation", subject, body + "\r\nCan you help?", false},
		{"forward", "Subject: Fwd: " + RetrievalNoticePrefix + "1657", body, false},
		{"reply", "Subject: Re: " + RetrievalNoticePrefix + "1657", body, false},
		{"sender", "From: user@example.com\r\n" + subject, body, false},
		{"identity", "Message-ID: <msg@example.com>\r\n" + subject, body, false},
		{"suffix", subject + " more", body, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, IsRetrievalNotice([]byte(tc.headers+"\r\n\r\n"+tc.body)))
		})
	}
}
