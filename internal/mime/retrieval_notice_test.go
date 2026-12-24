package mime

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsRetrievalNotice(t *testing.T) {
	const subject = "Subject: Retrieval using the IMAP4 protocol failed for the following message: 1657"
	const fields = "The server couldn't retrieve the following message:\r\n\r\n" +
		"Subject: \"Example\"\r\nFrom: \"Alex Example\" (\"alex@example.com\")\r\n"
	const date = "Sent date: 4/27/2024 12:58:40 PM\r\n\r\n"
	const closing = "The message hasn't been deleted. You might be able to view it using either Outlook or Outlook Web App. " +
		"You can also contact the sender to find out what the message says."
	const body = fields + date + closing
	for _, tc := range []struct {
		name, headers, body string
		want                bool
	}{
		{"Exchange", "From: \"Microsoft Exchange Server\"\r\n" + subject, body, true},
		{"other name", "From: Mail Service\r\n" + subject, body, true},
		{"folded", "From: Exchange\r\nSubject: Retrieval using the IMAP4 protocol failed for the following message:\r\n 42", body, true},
		{"missing From", subject, body, true},
		{"empty From", "From: \r\n" + subject, body, true},
		{"24-hour date", subject, fields + "Sent date: 07.04.2022 21:49:08\r\n\r\n" + closing, true},
		{"decoded", "Content-Transfer-Encoding: quoted-printable\r\n" + subject,
			fields + "Sent date: 6/12/2024 11:11:15 AM\r\n\r\n" +
				"The message hasn=27t been deleted. You might be able to view it using eit=\r\n" +
				"her Outlook or Outlook Web App. You can also contact the sender to find out=\r\n" +
				" what the message says.", true},
		{"draft", "From: Support:;\r\n" + subject, "> " + body, false},
		{"no sender draft", subject, "See below\r\n" + body, false},
		{"inline comment", subject, fields + date + "Can you resend this?\r\n" + closing, false},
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
