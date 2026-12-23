package reddit

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"go.kenn.io/msgvault/internal/httpretry"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client reads public listings. One instance belongs to one cancellable run.
type Client struct {
	TokenURL              string
	APIBase               string
	HTTP                  *http.Client
	id, secret, userAgent string
	token                 oauth2.TokenSource
	resume                time.Time
}

// redditOAuthEndpoint is the Reddit OAuth2 client-credentials endpoint.
const redditOAuthEndpoint = "https://www.reddit.com/api/v1/access_token"

func NewClient(id, secret, userAgent string) *Client {
	return &Client{TokenURL: redditOAuthEndpoint, APIBase: "https://oauth.reddit.com", HTTP: &http.Client{Timeout: 30 * time.Second}, id: id, secret: secret, userAgent: userAgent}
}

type agentTransport struct {
	base  http.RoundTripper
	agent string
}

func (t agentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("User-Agent", t.agent)
	return t.base.RoundTrip(clone)
}
func (c *Client) page(ctx context.Context, name, after string) (listing, error) {
	var page listing
	client := *c.HTTP
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client.Transport = agentTransport{transport, c.userAgent}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if c.token == nil {
		config := clientcredentials.Config{ClientID: c.id, ClientSecret: c.secret, TokenURL: c.TokenURL, AuthStyle: oauth2.AuthStyleInHeader}
		c.token = config.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, &client))
	}
	token, err := c.token.Token()
	if err != nil {
		if ctx.Err() != nil {
			return page, ctx.Err()
		}
		var refused *oauth2.RetrieveError
		if errors.As(err, &refused) && refused.Response != nil {
			switch status := refused.Response.StatusCode; status {
			case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
				return page, fmt.Errorf("app credentials refused by Reddit (HTTP %d)", status)
			default:
				return page, fmt.Errorf("app token request to Reddit failed (HTTP %d)", status)
			}
		}
		return page, errors.New("app token request to Reddit failed")
	}
	if delay := time.Until(c.resume); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return page, ctx.Err()
		case <-timer.C:
		}
	}
	endpoint := c.APIBase + "/" + name + "/new?" + url.Values{"limit": {"100"}, "raw_json": {"1"}, "after": {after}}.Encode()
	response, err := httpretry.Do(ctx, 3, httpretry.DefaultMaxRetryAfter, func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token.AccessToken)
		res, err := client.Do(req)
		if err == nil {
			remaining, e1 := strconv.ParseFloat(res.Header.Get("X-Ratelimit-Remaining"), 64)
			reset, e2 := strconv.ParseFloat(res.Header.Get("X-Ratelimit-Reset"), 64)
			if e2 == nil && reset > 0 {
				delay := time.Duration(math.Min(reset, httpretry.DefaultMaxRetryAfter.Seconds()) * float64(time.Second))
				if e1 == nil && remaining < 1 {
					c.resume = time.Now().Add(delay)
				}
				if res.StatusCode == http.StatusTooManyRequests && res.Header.Get("Retry-After") == "" {
					res.Header.Set("Retry-After", strconv.Itoa(int(math.Ceil(delay.Seconds()))))
				}
			}
		}
		return res, err
	}, func(res *http.Response) bool {
		return res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500
	})
	if err != nil {
		if ctx.Err() != nil {
			return page, ctx.Err()
		}
		return page, errors.New("listing request to Reddit failed")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusNotFound || response.StatusCode >= 300 && response.StatusCode < 400 {
		return page, fmt.Errorf("%s is private, banned or does not exist", name)
	}
	if response.StatusCode != http.StatusOK {
		return page, fmt.Errorf("listing from Reddit failed (HTTP %d)", response.StatusCode)
	}
	const bound = 32 << 20
	raw, err := io.ReadAll(io.LimitReader(response.Body, bound+1))
	if err != nil {
		return page, errors.New("read Reddit listing")
	}
	if len(raw) > bound {
		return page, errors.New("listing from Reddit exceeds size limit")
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return page, errors.New("invalid Reddit listing JSON")
	}
	if page.Kind != "Listing" {
		return page, errors.New("expected Reddit Listing")
	}
	for _, child := range page.Data.Children {
		if child.Kind != "t3" || !fullname.MatchString(child.Data.Name) || !strings.EqualFold("r/"+child.Data.Subreddit, name) {
			return listing{}, errors.New("invalid Reddit post identity")
		}
	}
	return page, nil
}
