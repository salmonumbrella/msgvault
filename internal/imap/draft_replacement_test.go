package imap

import (
	"fmt"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildDraftReplacementPreservesBaselineBytes(t *testing.T) {
	requirements := require.New(t)
	currentRaw := []byte("From: Alice Example <alice@example.test>\r\n" +
		"To: Bob Example <bob@example.test>\r\n" +
		"Cc: Carol Example <carol@example.test>\r\n" +
		"Bcc: Secret Example <secret@example.test>\r\n" +
		"Reply-To: Replies Example <replies@example.test>\r\n" +
		"Subject: =?UTF-8?Q?R=C3=A9sum=C3=A9_=E2=9C=93?=\r\n" +
		"Message-ID: <old@example.test>\r\n" +
		"In-Reply-To: <parent@example.test>\r\n" +
		"References: <root@example.test> <parent@example.test> <ancestor@example.test> <older@example.test> <first@example.test>\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n\r\n" +
		"old\r\n")
	// These bytes came from origin/main's independent BuildDraftReplacement implementation.
	want := "Date: Wed, 23 Sep 2026 12:34:56 +0000\r\n" +
		"From: \"Alice Example\" <alice@example.test>\r\n" +
		"To: \"Bob Example\" <bob@example.test>\r\n" +
		"Cc: \"Carol Example\" <carol@example.test>\r\n" +
		"Bcc: \"Secret Example\" <secret@example.test>\r\n" +
		"Reply-To: Replies Example <replies@example.test>\r\n" +
		"Subject: =?UTF-8?q?R=C3=A9sum=C3=A9_=E2=9C=93?=\r\n" +
		"Message-ID: <replacement@example.test>\r\n" +
		"In-Reply-To: <parent@example.test>\r\n" +
		"References: <root@example.test> <parent@example.test> <ancestor@example.test>\r\n" +
		" <older@example.test> <first@example.test>\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=\"utf-8\"\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n\r\n"
	replacement, err := BuildDraftReplacement(
		currentRaw, "", time.Date(2026, time.September, 23, 12, 34, 56, 0, time.UTC), "replacement@example.test",
	)
	requirements.NoError(err)
	requirements.Equal([]byte(want), replacement.Raw)
	requirements.Equal("Résumé ✓", replacement.Parsed.Subject)
	requirements.Empty(replacement.Parsed.BodyText)
}

func TestBuildDraftReplacementPreservesCcOnlyEnvelope(t *testing.T) {
	requirements := require.New(t)
	result, err := BuildDraftReplacement([]byte("From: alice@example.com\r\nCc: carol@example.com\r\nBcc: secret@example.com\r\n\r\nold\r\n"), "new", time.Now(), "cc-only@example.com")
	requirements.NoError(err)
	requirements.Empty(result.Parsed.To)
	requirements.Len(result.Parsed.Cc, 1)
	requirements.Len(result.Parsed.Bcc, 1)
}

func TestBuildDraftReplacementRejectsMalformedOrRichDraft(t *testing.T) {
	requirements := require.New(t)
	for _, raw := range []string{
		"From: alice@example.com\r\nTo: bob@example.com\r\nContent-Type: broken;\r\n\r\nold",
		"From: alice@example.com\r\nTo: bob@example.com\r\nContent-Type: text/html\r\n\r\nold",
	} {
		_, err := BuildDraftReplacement([]byte(raw), "new", time.Now(), "")
		requirements.Error(err)
	}
	_, err := BuildDraftReplacement([]byte("From: alice@example.com\r\nTo: bob@example.com\r\n\r\nold"), "bad\x00body", time.Now(), "")
	requirements.Error(err)
}

func replacementDrafts(t *testing.T) map[string][]byte {
	t.Helper()
	return map[string][]byte{
		"plain":   []byte("From: sender@example.test\r\nTo: recipient@example.test\r\n\r\nold"),
		"forward": buildTestForward(t, "old").Raw,
		"rich": []byte("From: sender@example.test\r\nTo: recipient@example.test\r\nContent-Type: multipart/alternative; boundary=a\r\n\r\n" +
			"--a\r\nContent-Type: text/plain\r\n\r\nold\r\n--a\r\nContent-Type: text/html\r\n\r\n<p>old</p>\r\n--a--\r\n"),
	}
}

func TestBuildIMAPDraftReplacementHeaders(t *testing.T) {
	const settings = "Importance: high\r\nX-Priority: 1 (Highest)\r\n" +
		"Disposition-Notification-To: owner@example.test\r\n" +
		"X-Mozilla-Draft-Info: internal/draft; receipt=1\r\n" +
		"x-Custom: first\r\n\tcontinued\r\nX-CUSTOM: second\r\n"
	for name, raw := range replacementDrafts(t) {
		t.Run(name, func(t *testing.T) {
			replacement, err := BuildIMAPDraftReplacement(append([]byte(settings), raw...), "updated", time.Now(), "")
			require.NoError(t, err)
			assert.Contains(t, string(replacement.Raw), settings)
			assert.Empty(t, replacement.LostHeaders)
		})
	}
}

func TestBuildIMAPDraftReplacementLostHeaders(t *testing.T) {
	for name, raw := range replacementDrafts(t) {
		t.Run(name, func(t *testing.T) {
			headers := "Received: first\r\nReceived: second\r\nDKIM-Signature: stale\r\n" +
				"Content-Length: 3\r\nContent-MD5: stale\r\n" +
				"To: two@example.test\r\nCc: a@example.test\r\nCc: b@example.test\r\n" +
				"Bcc: c@example.test\r\nBcc: d@example.test\r\n"
			if name != "forward" {
				headers += "Subject: \r\nContent-Transfer-Encoding: 8bit\r\n"
			}
			edited, err := BuildIMAPDraftReplacement(append([]byte(headers), raw...), "updated", time.Now(), "")
			require.NoError(t, err)
			assert.Empty(t, edited.LostHeaders)
			assert.NotContains(t, string(edited.Raw), "Received:")
			assert.NotContains(t, string(edited.Raw), "DKIM-Signature:")

			for _, bad := range []string{"bad\x00value", "bad\xffvalue"} {
				input := append([]byte("X-Custom: kept\r\nX-Custom: "+bad+"\r\n"), raw...)
				edited, err := BuildIMAPDraftReplacement(input, "updated", time.Now(), "")
				if name == "rich" {
					require.Error(t, err)
					continue
				}
				require.NoError(t, err)
				assert.Equal(t, []string{"X-Custom"}, edited.LostHeaders)
				assert.Contains(t, string(edited.Raw), "X-Custom: kept")
				assert.NotContains(t, string(edited.Raw), bad)
			}
		})
	}
}

func TestBuildIMAPDraftReplacementThreadHeaders(t *testing.T) {
	const thread = "In-Reply-To: <parent@example.test>\r\nReferences: <root@example.test>\r\n"
	for name, raw := range replacementDrafts(t) {
		t.Run(name, func(t *testing.T) {
			edited, err := BuildIMAPDraftReplacement(append([]byte(thread), raw...), "updated", time.Now(), "")
			require.NoError(t, err)
			message, err := mail.ReadMessage(strings.NewReader(string(edited.Raw)))
			require.NoError(t, err)
			assert.Equal(t, []string{"<parent@example.test>"}, message.Header["In-Reply-To"])
			assert.Equal(t, []string{"<root@example.test>"}, message.Header["References"])
		})
	}
}

func TestBuildIMAPDraftReplacementRouting(t *testing.T) {
	for name, raw := range replacementDrafts(t) {
		t.Run(name, func(t *testing.T) {
			headers := "Sender: Assistant <assistant@example.test>\r\nReply-To: bookings@example.test\r\n"
			replacement, err := BuildIMAPDraftReplacement(append([]byte(headers), raw...), "updated", time.Now(), "")
			require.NoError(t, err)
			assert.Contains(t, string(replacement.Raw), "Sender: Assistant <assistant@example.test>\r\n")
			reply, err := BuildReply(replacement.Raw, "recipient@example.test", "response", time.Now(), "")
			require.NoError(t, err)
			require.Len(t, reply.Parsed.To, 1)
			assert.Equal(t, "bookings@example.test", reply.Parsed.To[0].Email)

			quoted := "Sender: \"Front   Desk\" <\"booking  desk\"@example.test>\r\nReply-To: \"booking  desk\"@example.test\r\n"
			editedQuoted, err := BuildIMAPDraftReplacement(append([]byte(quoted), raw...), "updated", time.Now(), "")
			require.NoError(t, err)
			assert.Contains(t, string(editedQuoted.Raw), quoted)
			reply, err = BuildReply(editedQuoted.Raw, "recipient@example.test", "response", time.Now(), "")
			require.NoError(t, err)
			require.Len(t, reply.Parsed.To, 1)
			assert.Equal(t, "booking  desk@example.test", reply.Parsed.To[0].Email)

			addresses := make([]string, 50)
			for i := range addresses {
				addresses[i] = fmt.Sprintf("booking%02d@example.test", i)
			}
			folded := "Reply-To: " + strings.Join(addresses, ",\r\n\t") + "\r\n"
			edited, err := BuildIMAPDraftReplacement(append([]byte(folded), raw...), "updated", time.Now(), "")
			require.NoError(t, err)
			head, _, found := strings.Cut(string(edited.Raw), "\r\n\r\n")
			require.True(t, found)
			message, err := mail.ReadMessage(strings.NewReader(string(edited.Raw)))
			require.NoError(t, err)
			got, err := message.Header.AddressList("Reply-To")
			require.NoError(t, err)
			require.Len(t, got, len(addresses))
			for i, address := range got {
				assert.Equal(t, addresses[i], address.Address)
			}
			for line := range strings.SplitSeq(head, "\r\n") {
				assert.LessOrEqual(t, len(line), 998)
			}

			for _, invalid := range []string{
				"Sender: a@example.test, b@example.test",
				"Sender: a@example.test\r\nSender: b@example.test",
				"Sender : first@example.test\r\nSender: second@example.test",
				"Reply-To : first@example.test\r\nReply-To: second@example.test",
				"Reply-To: invalid",
				"Reply-To: nobody:;",
				"Reply-To: a@example.test\r\nReply-To: b@example.test",
				"Sender: a@example.test (front\x00desk)",
				"Sender: a@example.test (front\rdesk)",
				"Sender: a@example.test (front\x7fdesk)",
				"Sender: a@example.test (front\xffdesk)",
				"Reply-To: a@example.test (front\x00desk)",
				"Reply-To: a@example.test (front\rdesk)",
				"Reply-To: a@example.test (front\x7fdesk)",
				"Reply-To: a@example.test (front\xffdesk)",
				"Reply-To: a@example.test (front \xc3\r\n \xa9 desk)",
			} {
				_, err := BuildIMAPDraftReplacement(append([]byte(invalid+"\r\n"), raw...), "updated", time.Now(), "")
				assert.Error(t, err, "%q", invalid)
			}
		})
	}
}
