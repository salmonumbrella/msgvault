// Package smtpsubmit submits a single approved MIME message over SMTP.
// The caller owns send authorization, policy, and durable recording.
package smtpsubmit

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Endpoint requires SMTP AUTH PLAIN over verified TLS. By default TLS
// begins immediately. STARTTLS requires a successful upgrade before AUTH.
type Endpoint struct {
	Host               string
	Port               uint16
	STARTTLS           bool
	Username, Password string
}

// ErrUnknown means the server may have accepted the message. Do not retry.
var ErrUnknown = errors.New("SMTP acceptance unknown")

// Submit returns the bare Message-ID and nil on acceptance. A non-nil
// error means no acceptance unless errors.Is(err, ErrUnknown).
func (e Endpoint) Submit(ctx context.Context, raw []byte, approved Envelope) (string, error) {
	if e.Host == "" || strings.TrimSpace(e.Host) != e.Host || e.Port == 0 || e.Username == "" || e.Password == "" || strings.ContainsAny(e.Username, "\x00") || strings.ContainsAny(e.Password, "\x00") {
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
		return id, err
	}
	defer conn.Close()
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
		var reply *textproto.Error
		if errors.As(err, &reply) && reply.Code >= 400 && reply.Code < 600 {
			return errors.New("SMTP message rejected")
		}
		return ErrUnknown
	}
	return nil
}
