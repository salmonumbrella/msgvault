package reddit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	api "github.com/vartanbeno/go-reddit/v2/reddit"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/httpretry"
	"go.kenn.io/msgvault/internal/providercredentials"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// The token POST needs the same identifying User-Agent as API reads.
type transport struct {
	base  http.RoundTripper
	agent string
}

func (t transport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("User-Agent", t.agent)
	resp, err := t.base.RoundTrip(r)
	if err == nil {
		// go-reddit rejects literal "0" before decoding even a successful
		// response. Its quota parser still reads "0.0" as zero.
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && resp.Header.Get("X-Ratelimit-Remaining") == "0" {
			resp.Header.Set("X-Ratelimit-Remaining", "0.0")
		}
		// go-reddit buffers the response to check for errors even on HTTP 200.
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.LimitReader(resp.Body, 8<<20), resp.Body}
	}
	return resp, err
}

type client struct {
	api  *api.Client
	next time.Time
}

func newClient(ctx context.Context, cfg config.RedditConfig, version string, base http.RoundTripper) (*client, error) {
	id, contact := strings.TrimSpace(cfg.ClientID), strings.TrimSpace(cfg.Contact)
	if id == "" || contact == "" || strings.ContainsAny(contact, "\r\n") {
		return nil, errors.New("set [reddit] client_id and contact")
	}
	secret, err := providercredentials.ResolveSecret("", cfg.ClientSecretFile, cfg.ClientSecretEnv)
	if err != nil {
		return nil, err
	}
	if secret == "" {
		return nil, errors.New("set [reddit] client_secret_file or client_secret_env")
	}
	agent := "msgvault/" + version + " (" + contact + ")"
	httpClient := http.Client{
		Transport: transport{base, agent}, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	const endpoint = "https://www.reddit.com/api/v1/access_token"
	grant := clientcredentials.Config{
		ClientID: id, ClientSecret: secret,
		TokenURL: endpoint, AuthStyle: oauth2.AuthStyleInHeader,
	}
	auth := httpClient
	auth.Transport = &oauth2.Transport{
		Base:   httpClient.Transport,
		Source: grant.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, &httpClient)),
	}
	c, err := api.NewReadonlyClient(
		api.WithBaseURL("https://oauth.reddit.com/"), api.WithHTTPClient(&auth),
	)
	if err != nil {
		return nil, fmt.Errorf("create Reddit client: %w", err)
	}
	return &client{api: c}, nil
}

// get shares quota across subreddits. Never expose API or OAuth errors,
// which can contain response bodies.
func (c *client) get(ctx context.Context, path string, out any) error {
	req, err := c.api.NewRequest(http.MethodGet, path, nil)
	if err != nil {
		return errors.New("invalid Reddit request")
	}
	for attempt := 0; ; attempt++ {
		if delay := time.Until(c.next); delay > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}
		resp, err := c.api.Do(ctx, req, out)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if resp == nil {
			var failure *oauth2.RetrieveError
			if errors.As(err, &failure) && failure.Response != nil && failure.Response.StatusCode == http.StatusTooManyRequests {
				c.next = time.Now().Add(httpretry.RetryAfter(failure.Response.Header.Get("Retry-After"), attempt, httpretry.ProviderMaxRetryAfter))
				if attempt == 0 {
					continue
				}
			}
			return errors.New("subreddit request failed; check app credentials and connectivity")
		}
		if resp.Rate.Remaining == 0 {
			c.next = resp.Rate.Reset
		}
		if err == nil {
			return nil
		}
		var rate *api.RateLimitError
		if resp.StatusCode == http.StatusTooManyRequests || errors.As(err, &rate) {
			until := time.Now().Add(httpretry.RetryAfter(resp.Header.Get("Retry-After"), attempt, httpretry.ProviderMaxRetryAfter))
			if until.After(c.next) {
				c.next = until
			}
			if attempt == 0 {
				continue
			}
			return errors.New("provider rate limit reached")
		}
		return fmt.Errorf("invalid Reddit response (HTTP %d)", resp.StatusCode)
	}
}

func (c *client) public(ctx context.Context, name string) error {
	var about struct {
		Kind string
		Data api.Subreddit
	}
	if err := c.get(ctx, name+"/about", &about); err != nil {
		return err
	}
	if about.Kind != "t5" || about.Data.Type != "public" || !strings.EqualFold("r/"+about.Data.Name, name) {
		return errors.New("expected a matching public subreddit")
	}
	return nil
}

type listing struct {
	After    string
	Children []struct {
		Kind string
		Data post
	}
}

var fullname = regexp.MustCompile(`^t3_[a-z0-9]{1,32}$`)

func (c *client) page(ctx context.Context, name, after string) (listing, error) {
	var response struct {
		Kind string
		Data listing
	}
	query := url.Values{"limit": {"100"}, "raw_json": {"1"}}
	if after != "" {
		query.Set("after", after)
	}
	if err := c.get(ctx, name+"/new?"+query.Encode(), &response); err != nil {
		return listing{}, err
	}
	page := response.Data
	if response.Kind != "Listing" || page.Children == nil || len(page.Children) > 100 || page.After != "" && !fullname.MatchString(page.After) {
		return listing{}, errors.New("invalid Reddit listing")
	}
	for _, child := range page.Children {
		p := child.Data
		if child.Kind != "t3" || !strings.EqualFold("r/"+p.SubredditName, name) || !fullname.MatchString(p.FullID) || p.FullID != "t3_"+p.ID {
			return listing{}, errors.New("invalid or mismatched Reddit post")
		}
	}
	return page, nil
}
