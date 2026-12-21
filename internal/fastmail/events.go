package fastmail

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/tmaxmax/go-sse"
	"github.com/yosida95/uritemplate/v3"
)

// ErrAccessDenied indicates the configured token cannot access JMAP.
var ErrAccessDenied = errors.New("fastmail JMAP access denied")

func denied(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}

const pingInterval = time.Minute

// WatchMail opens one JMAP event stream. Each wake requests reconciliation
// from the archive's own progress. Never carry event IDs across connections.
// The optional healthy callback reports sustained activity once per stream.
func (c *Client) WatchMail(ctx context.Context, healthy, wake func()) error {
	endpoint, session, account, err := c.discover(ctx, mailCapability)
	if err != nil {
		return err
	}
	template, err := uritemplate.New(session.EventSourceURL)
	if err != nil || session.EventSourceURL == "" {
		return errors.New("invalid JMAP event source template")
	}
	raw, err := template.Expand(uritemplate.Values{
		"types":      uritemplate.String("Email,Mailbox"),
		"closeafter": uritemplate.String("no"),
		"ping":       uritemplate.String(strconv.Itoa(int(pingInterval / time.Second))),
	})
	if err != nil || raw == "" {
		return errors.New("expand JMAP event source template")
	}
	stream, err := resolveAPIURL(endpoint, raw)
	if err != nil {
		return err
	}
	return c.readEvents(ctx, stream.String(), account, healthy, wake, 3*pingInterval)
}

func (c *Client) readEvents(ctx context.Context, endpoint, account string, healthy, wake func(), silence time.Duration) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return errors.New("create JMAP event request")
	}
	setRequestHeaders(req, c.apiToken, false)
	req.Header.Set("Accept", "text/event-stream")
	// Keep discovery bounded, but allow a healthy stream to run indefinitely.
	client := *c.httpClient
	client.Timeout = 0
	timer := time.AfterFunc(silence, cancel)
	defer timer.Stop()
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("JMAP event stream transport failure")
	}
	defer func() { _ = resp.Body.Close() }()
	if denied(resp.StatusCode) {
		return ErrAccessDenied
	}
	if !validEventStream(resp) {
		return errors.New("invalid JMAP event stream response")
	}
	started := time.Now()
	reader := &eventReader{Reader: resp.Body, timer: timer, silence: silence}
	for event, err := range sse.Read(reader, nil) {
		if err != nil || ctx.Err() != nil {
			break
		}
		// A server may send a state change and immediately drop the stream.
		// Only sustained activity should reset reconnect backoff.
		if healthy != nil && (event.Type == "ping" || event.Type == "state") && time.Since(started) >= pingInterval {
			healthy()
			healthy = nil
		}
		if event.Type == "state" && mailChanged(event.Data, account) {
			wake()
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return io.ErrUnexpectedEOF
}

func validEventStream(resp *http.Response) bool {
	// go-sse v0.11 checks only the first token of a mixed Content-Type.
	// Require a single event stream media type, allowing MIME parameters.
	types := resp.Header.Values("Content-Type")
	if resp.StatusCode != http.StatusOK || len(types) != 1 {
		return false
	}
	media, _, err := mime.ParseMediaType(types[0])
	return err == nil && media == "text/event-stream"
}

// Reset on bytes, including comment heartbeats. A JMAP stream never ends
// normally. Reporting unexpected EOF also keeps sse.Read from dispatching
// an unterminated final event.
type eventReader struct {
	io.Reader

	timer   *time.Timer
	silence time.Duration
}

func (r *eventReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		r.timer.Reset(r.silence)
	}
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

func mailChanged(data, account string) bool {
	var change struct {
		Type    string                       `json:"@type"`
		Changed map[string]map[string]string `json:"changed"`
	}
	if json.Unmarshal([]byte(data), &change) != nil || change.Type != "StateChange" {
		return false
	}
	states := change.Changed[account]
	return states["Email"] != "" || states["Mailbox"] != ""
}
