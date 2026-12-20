package smtpsubmit

import (
	"bufio"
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
		assert.Error(t, err, raw)
	}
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
	for _, tc := range []struct {
		name     string
		startTLS bool
		final    string
	}{
		{"accepted", false, "250 accepted"},
		{"upgraded", true, "250 accepted"},
		{"refused recipient", false, ""},
		{"rejected", false, "550 rejected"},
		{"lost reply", true, ""},
		{"no upgrade", true, ""},
		{"wrong host", false, ""},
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
			_, wire, err := prepare([]byte(message), approval())
			require.NoError(t, err)
			result := make(chan error, 1)
			go func() {
				err := endpoint.submit(client, clientTLS, wire, approval())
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
				send("250-server\r\n250 STARTTLS")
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
			send("250-server\r\n250 AUTH PLAIN")
			expect("AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00user\x00"+endpoint.Password)))
			send("235 authenticated")
			expect("MAIL FROM:<" + from + ">")
			send("250 ok")
			for _, addr := range approval().Recipients {
				expect("RCPT TO:<" + addr + ">")
				if addr == "blind@example.org" && tc.name == "refused recipient" {
					send("550 refused blind@example.org")
					require.EqualError(t, <-result, "SMTP recipient refused")
					return
				}
				send("250 ok")
			}
			expect("DATA")
			send("354 proceed")
			for line := range strings.SplitSeq(strings.TrimSuffix(string(wire), "\r\n"), "\r\n") {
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
