package beeper

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// Keep the token and contact queries on the configured Desktop endpoint.
// Copy both clients so other concurrent requests keep their redirect policy.
func (c *Client) withoutRedirects() *Client {
	client := *c
	h := *c.http
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.http = &h
	return &client
}

// SearchContacts returns exact and fuzzy hits. Never propagate fetch errors
// here: they can contain both the query URL and the provider response.
func (c *Client) SearchContacts(ctx context.Context, accountID, identifier string) ([]User, error) {
	path := "/v1/accounts/" + url.PathEscape(accountID) + "/contacts?query=" + url.QueryEscape(identifier)
	body, err := c.withoutRedirects().fetch(ctx, path, 1<<20, false)
	var result struct {
		Items []User `json:"items"`
	}
	if err != nil || json.Unmarshal(body, &result) != nil || result.Items == nil {
		return nil, errors.New("contact search failed")
	}
	return result.Items, nil
}

// StartChat asks Desktop to open or reuse a DM. No text, invitations or retries.
func (c *Client) StartChat(ctx context.Context, accountID, userID string) (string, error) {
	body, err := json.Marshal(map[string]any{
		"accountID": accountID, "user": map[string]string{"id": userID}, "allowInvite": false,
	})
	if err != nil {
		return "", errors.New("invalid chat request")
	}
	data, err := c.writeOnce(ctx, http.MethodPost, "/v1/chats/start", "application/json", bytes.NewReader(body), c.http.Timeout)
	var result struct {
		ID string `json:"id"`
	}
	if err != nil {
		if failure, ok := errors.AsType[*WriteError](err); ok {
			return "", &WriteError{Status: failure.Status, Err: errors.New("chat start failed")}
		}
		return "", errors.New("chat start failed")
	}
	if json.Unmarshal(data, &result) != nil || strings.TrimSpace(result.ID) == "" {
		return "", &WriteError{Err: errors.New("chat start failed")}
	}
	return result.ID, nil
}
