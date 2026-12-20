package smtpsubmit

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	from    = "alias@example.org"
	blind   = "bCc: Blind <blind@example.org>,\r\n\tother@example.org\r\n"
	message = "From: Alias <" + from + ">\r\nTo: to@example.org\r\n" + blind +
		"Cc: cc@example.org\r\nMessage-ID: <reply@example.org>\r\nIn-Reply-To: <original@example.org>\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=part\r\n\r\n" +
		"--part\r\nContent-Type: text/plain\r\n\r\nBcc: body\r\n.line\r\n--part--\r\n"
)

func approval() Envelope {
	return Envelope{From: from, Recipients: []string{"to@example.org", "cc@example.org", "other@example.org", "blind@example.org"}}
}

func TestPrepare(t *testing.T) {
	id, wire, err := prepare([]byte(message), approval())
	require.NoError(t, err)
	assert.Equal(t, "reply@example.org", id)
	assert.Equal(t, strings.Replace(message, blind, "", 1), string(wire))
	for _, raw := range []string{
		strings.Replace(message, from, "unapproved@example.org", 1),
		strings.Replace(message, "blind@example.org", "hidden@example.org", 1),
		strings.Replace(message, blind, "", 1),
		"Bcc: extra@example.org\r\n" + message,
		"From: " + from + "\r\n" + message,
		"Message-ID: <another@example.org>\r\n" + message,
		"Bcc : extra@example.org\r\n" + message,
		"Resent-Bcc: extra@example.org\r\n" + message,
		strings.Replace(message, "\r\n", "\n", 1),
	} {
		_, _, err := prepare([]byte(raw), approval())
		assert.Errorf(t, err, "%s", raw)
	}
}

func TestEmptyBcc(t *testing.T) {
	raw := strings.Replace(message, blind, "Bcc:\r\n", 1)
	approved := Envelope{From: from, Recipients: []string{"to@example.org", "cc@example.org"}}
	_, wire, err := prepare([]byte(raw), approved)
	require.NoError(t, err)
	assert.Equal(t, strings.Replace(message, blind, "", 1), string(wire))
	_, _, err = prepare([]byte(raw), approval())
	assert.Error(t, err)
}

func TestMessageID(t *testing.T) {
	for _, invalid := range []string{"<one@example.org> <two@example.org>", "<one@two@three>", "<reply@[bad literal]>", "<reply@[unclosed>"} {
		_, _, err := prepare([]byte(strings.Replace(message, "<reply@example.org>", invalid, 1)), approval())
		assert.Errorf(t, err, "%s", invalid)
	}
	raw := strings.Replace(message, "<reply@example.org>", "<reply@[local]>", 1)
	id, _, err := prepare([]byte(raw), approval())
	require.NoError(t, err)
	assert.Equal(t, "reply@[local]", id)
}

func TestLineLimit(t *testing.T) {
	limit := strings.Repeat("é", 499)
	_, _, err := prepare([]byte("X: "+strings.Repeat("a", 995)+"\r\n"+message+limit), approval())
	require.NoError(t, err)
	for name, raw := range map[string]string{
		"header": "X: " + strings.Repeat("a", 996) + "\r\n" + message,
		"body":   message + limit + "x\r\nnext\r\n",
		"final":  message + limit + "x",
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := prepare([]byte(raw), approval())
			assert.Error(t, err)
		})
	}
}

func TestSubmitPreflight(t *testing.T) {
	valid := Endpoint{Host: "smtp.example.org", Port: 465, Username: "user", Password: rand.Text()}
	for _, invalidate := range []func(*Endpoint){
		func(e *Endpoint) { e.Host = "" },
		func(e *Endpoint) { e.Port = 0 },
		func(e *Endpoint) { e.Username = "" },
		func(e *Endpoint) { e.Password = "" },
		func(e *Endpoint) { e.Password += "\x00" },
	} {
		e := valid
		invalidate(&e)
		id, err := e.Submit(t.Context(), []byte(message), approval())
		require.EqualError(t, err, "missing or invalid SMTP endpoint or credentials")
		assert.Empty(t, id)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	id, err := valid.Submit(ctx, []byte(message), approval())
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, id)
}

func fixtureTLS(t *testing.T) (*tls.Config, *tls.Config) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"smtp.example.org"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &tls.Config{RootCAs: pool, ServerName: "smtp.example.org", MinVersion: tls.VersionTLS12}, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
}

func TestSubmission(t *testing.T) {
	draft, _, _ := strings.Cut(message, "MIME-Version:")
	draft += "Content-Transfer-Encoding: quoted-printable\r\n\r\n"
	const accepted = "250 accepted"
	const utfHeader = "Subject: café\r\n"
	for _, tc := range []struct {
		name               string
		startTLS           bool
		final              string
		prefix, suffix     string
		raw                string
		extensions, params string
		missing            string
	}{
		{name: "accepted", final: accepted},
		{name: "empty body", raw: draft, final: accepted},
		{name: "unterminated body", raw: draft + "draft", final: accepted},
		{name: "terminated body", raw: draft + "draft\r\n", final: accepted},
		{name: "trailing blank line", raw: draft + "draft\r\n\r\n", final: accepted},
		{name: "dot at line limit", raw: draft + "." + strings.Repeat("a", 997), final: accepted},
		{name: "upgraded", startTLS: true, final: accepted},
		{name: "refused recipient"},
		{name: "rejected", final: "550 rejected"},
		{name: "lost reply", startTLS: true},
		{name: "no upgrade", startTLS: true},
		{name: "wrong host"},
		{name: "missing SMTPUTF8", prefix: utfHeader, extensions: "250-8BITMIME\r\n", missing: "SMTPUTF8 required for message headers"},
		{name: "missing 8BITMIME", startTLS: true, suffix: "café", extensions: "250-SMTPUTF8\r\n", missing: "8BITMIME required for message body"},
		{name: "negotiated", startTLS: true, prefix: utfHeader, suffix: "café", final: accepted,
			extensions: "250-8BITMIME\r\n250-SMTPUTF8\r\n", params: " BODY=8BITMIME SMTPUTF8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clientTLS, serverTLS := fixtureTLS(t)
			client, server := net.Pipe()
			deadline := time.Now().Add(5 * time.Second)
			require.NoError(t, client.SetDeadline(deadline))
			require.NoError(t, server.SetDeadline(deadline))
			endpoint := Endpoint{Host: clientTLS.ServerName, Username: "user", Password: rand.Text(), STARTTLS: tc.startTLS}
			if tc.name == "wrong host" {
				clientTLS.ServerName = "wrong.example.org"
			}
			approved := approval()
			raw := tc.raw
			if raw == "" {
				raw = tc.prefix + message + tc.suffix
			}
			_, wire, err := prepare([]byte(raw), approved)
			require.NoError(t, err)
			result := make(chan error, 1)
			go func() {
				err := endpoint.submit(client, clientTLS, wire, approved)
				_ = client.Close()
				result <- err
				close(result)
			}()
			t.Cleanup(func() {
				_ = server.Close()
				for range result {
				}
			})
			var conn net.Conn = server
			reader := bufio.NewReader(conn)
			send := func(line string) {
				t.Helper()
				_, err := fmt.Fprintf(conn, "%s\r\n", line)
				require.NoError(t, err)
			}
			expect := func(line string) {
				t.Helper()
				got, err := reader.ReadString('\n')
				require.NoError(t, err)
				require.Equal(t, line+"\r\n", got)
			}
			if tc.startTLS {
				send("220 hello")
				expect("EHLO localhost")
				if tc.name == "no upgrade" {
					send("250-server\r\n250 AUTH PLAIN")
					require.Error(t, <-result)
					return
				}
				send("250-server\r\n250-8BITMIME\r\n250 STARTTLS")
				expect("STARTTLS")
				send("220 upgrade")
			}
			secure := tls.Server(server, serverTLS)
			if tc.name == "wrong host" {
				require.Error(t, secure.HandshakeContext(t.Context()))
				require.Error(t, <-result)
				return
			}
			require.NoError(t, secure.HandshakeContext(t.Context()))
			conn = secure
			reader.Reset(conn)
			if !tc.startTLS {
				send("220 hello")
			}
			expect("EHLO localhost")
			send("250-server\r\n" + tc.extensions + "250 AUTH PLAIN")
			if tc.missing != "" {
				require.EqualError(t, <-result, tc.missing)
				return
			}
			expect("AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00user\x00"+endpoint.Password)))
			send("235 authenticated")
			expect("MAIL FROM:<" + from + ">" + tc.params)
			send("250 ok")
			for _, addr := range []string{"blind@example.org", "cc@example.org", "other@example.org", "to@example.org"} {
				expect("RCPT TO:<" + addr + ">")
				if addr == "other@example.org" && tc.name == "refused recipient" {
					send("550 refused other@example.org")
					require.EqualError(t, <-result, "SMTP recipient refused")
					return
				}
				send("250 ok")
			}
			expect("DATA")
			send("354 proceed")
			for line := range strings.SplitSeq(strings.TrimSuffix(strings.Replace(raw, blind, "", 1), "\r\n"), "\r\n") {
				if strings.HasPrefix(line, ".") {
					line = "." + line
				}
				expect(line)
			}
			expect(".")
			if tc.final == "" {
				require.NoError(t, server.Close())
				require.ErrorIs(t, <-result, ErrUnknown)
				return
			}
			send(tc.final)
			if tc.name == "rejected" {
				require.EqualError(t, <-result, "SMTP message rejected")
			} else {
				require.NoError(t, <-result)
			}
		})
	}
}
