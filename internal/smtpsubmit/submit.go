// Package smtpsubmit submits a single approved MIME message over SMTP.
// The caller owns send authorization, policy, and durable recording.
package smtpsubmit

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Endpoint requires SMTP AUTH PLAIN over verified TLS. By default TLS
// begins immediately. STARTTLS requires a successful upgrade before AUTH.
type Endpoint struct {
	Host     string
	Port     uint16
	STARTTLS bool
	Username string
	Password string `json:"-"`
}

// ErrUnknown means the server may have accepted the message. Do not retry.
var ErrUnknown = errors.New("SMTP acceptance unknown")

// Submit returns the bare Message-ID and nil on acceptance. A non-nil
// error means no acceptance unless errors.Is(err, ErrUnknown).
// MIME must use CRLF. SMTP terminates a nonempty final body line with
// CRLF if absent, including for quoted-printable drafts.
func (e Endpoint) Submit(ctx context.Context, raw []byte, approved Envelope) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if e.Host == "" || strings.TrimSpace(e.Host) != e.Host || e.Port == 0 ||
		e.Username == "" || e.Password == "" ||
		strings.ContainsRune(e.Username, 0) || strings.ContainsRune(e.Password, 0) {
		return "", errors.New("missing or invalid SMTP endpoint or credentials")
	}
	approved.Recipients = slices.Clone(approved.Recipients)
	id, wire, err := prepare(raw, approved)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(e.Host, strconv.Itoa(int(e.Port))))
	if err != nil {
		return id, fmt.Errorf("dial SMTP server: %w", err)
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	config := &tls.Config{ServerName: e.Host, MinVersion: tls.VersionTLS12}
	return id, e.submit(conn, config, wire, approved)
}

func (e Endpoint) submit(conn net.Conn, config *tls.Config, wire []byte, envelope Envelope) error {
	if !e.STARTTLS {
		conn = tls.Client(conn, config)
	}
	c, err := smtp.NewClient(conn, e.Host)
	if err != nil {
		return errors.New("SMTP greeting failed")
	}
	if e.STARTTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("SMTP requires STARTTLS")
		}
		if err := c.StartTLS(config); err != nil {
			return errors.New("SMTP TLS upgrade failed")
		}
	}
	// net/smtp.Mail sets both parameters automatically when advertised.
	// Check the post-TLS capabilities against the actual transmitted bytes.
	header, body, _ := bytes.Cut(wire, []byte("\r\n\r\n"))
	if ok, _ := c.Extension("SMTPUTF8"); !ok && hasHighByte(header) {
		return errors.New("SMTPUTF8 required for message headers")
	}
	if ok, _ := c.Extension("8BITMIME"); !ok && hasHighByte(body) {
		return errors.New("8BITMIME required for message body")
	}
	// Never propagate server text, which may echo credentials or addresses.
	ok, methods := c.Extension("AUTH")
	if !ok || !slices.Contains(strings.Fields(strings.ToUpper(methods)), "PLAIN") {
		return errors.New("SMTP AUTH PLAIN unavailable")
	}
	if err := c.Auth(smtp.PlainAuth("", e.Username, e.Password, e.Host)); err != nil {
		return errors.New("SMTP authentication failed")
	}
	if err := c.Mail(envelope.From); err != nil {
		return errors.New("SMTP sender refused")
	}
	for _, address := range envelope.Recipients {
		if err := c.Rcpt(address); err != nil {
			return errors.New("SMTP recipient refused")
		}
	}
	w, err := c.Data()
	if err != nil {
		return errors.New("SMTP DATA refused")
	}
	// Close sends the terminator. Never defer it or send QUIT inside DATA.
	if _, err := w.Write(wire); err != nil {
		return errors.New("SMTP body write failed")
	}
	if err := w.Close(); err != nil {
		if reply, ok := errors.AsType[*textproto.Error](err); ok && reply.Code >= 400 && reply.Code < 600 {
			return errors.New("SMTP message rejected")
		}
		return ErrUnknown
	}
	return nil
}

func hasHighByte(data []byte) bool {
	for _, b := range data {
		if b >= utf8.RuneSelf {
			return true
		}
	}
	return false
}
