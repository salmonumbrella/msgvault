// Package zoomphone imports the authenticated user's Zoom Phone history.
package zoomphone

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/httpretry"
	"go.kenn.io/msgvault/internal/oauth"
	"go.kenn.io/msgvault/internal/search"
)

const DefaultBaseURL = "https://api.zoom.us/v2"

type Client struct {
	endpoint, token string
	http            *http.Client
}

func NewClient(ctx context.Context, baseURL string, command []string) (*Client, error) {
	if err := config.ValidateSecretCommand(command); err != nil {
		return nil, fmt.Errorf("zoom_phone.token_command: %w", err)
	}
	output, err := oauth.RunSecretCommand(ctx, command)
	if err != nil {
		return nil, fmt.Errorf("zoom_phone.token_command: %w", err)
	}
	token := strings.TrimSpace(string(output))
	if token == "" || strings.IndexFunc(token, unicode.IsSpace) >= 0 || strings.ContainsAny(token, `"{}`) {
		return nil, errors.New("zoom_phone.token_command must print only the access token")
	}
	return &Client{endpoint: baseURL + "/phone/users/me/call_history", token: token, http: &http.Client{
		Timeout:       2 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

type page struct {
	Elements []jsontext.Value `json:"call_elements"`
	Next     string           `json:"next_page_token"`
	Total    *int             `json:"total_records"`
}

func (c *Client) fetch(ctx context.Context, params url.Values) (page, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return page{}, errors.New("invalid Zoom Phone request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := httpretry.Do(ctx, 3, httpretry.DefaultMaxRetryAfter, func() (*http.Response, error) {
		return c.http.Do(req)
	}, func(resp *http.Response) bool { return resp.StatusCode == http.StatusTooManyRequests })
	if err != nil {
		return page{}, fmt.Errorf("fetch Zoom Phone calls: %w", cmp.Or(ctx.Err(), errors.New("request failed")))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return page{}, fmt.Errorf("fetch Zoom Phone calls: HTTP %d", resp.StatusCode)
	}
	var p *page
	if err := json.UnmarshalRead(resp.Body, &p); err != nil || p == nil || (p.Elements == nil && (p.Total == nil || *p.Total != 0)) {
		return page{}, errors.New("invalid Zoom Phone call history response (HTTP 200)")
	}
	return *p, nil
}

func (c *Client) history(ctx context.Context, now time.Time, save func([]jsontext.Value) error) error {
	now = now.UTC().Truncate(time.Second)
	for from := search.SubtractMonths(now, 6); !from.After(now); {
		next := time.Date(from.Year(), from.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		to := next.Add(-time.Second)
		if to.After(now) {
			to = now
		}
		params := url.Values{"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}, "page_size": {"100"}}
		seen := map[string]bool{}
		for {
			p, err := c.fetch(ctx, params)
			if err != nil {
				return err
			}
			if err := save(p.Elements); err != nil {
				return err
			}
			if p.Next == "" {
				break
			}
			if seen[p.Next] {
				return errors.New("fetch Zoom Phone calls: repeated page token")
			}
			seen[p.Next] = true
			params.Set("next_page_token", p.Next)
		}
		from = next
	}
	return nil
}
