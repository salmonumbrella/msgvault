package daemonclient

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/pkg/client/generated"
)

const ProviderActionsVersion = "5.114.0"

func (c *Client) requireActionKeySupport(ctx context.Context, key string) error {
	if key == "" {
		return nil
	}
	if err := emailtags.ValidateActionKey(key); err != nil {
		return err
	}
	health, err := c.Health(ctx)
	if err != nil {
		return err
	}
	if health == nil || health.APISchemaVersion == nil || !apiSchemaVersionAtLeast(*health.APISchemaVersion, ProviderActionsVersion) {
		return errors.New("action_key requires daemon API 5.114.0 or newer")
	}
	return nil
}

func (c *Client) ListProviderActions(ctx context.Context, q emailtags.ActionQuery) (*emailtags.ActionList, error) {
	query := &generated.ListProviderActionsQuery{ActionKey: optionalString(q.Key), Failed: &q.Failed}
	if q.MessageID != 0 {
		query.MessageID = &q.MessageID
	}
	if q.Limit != 0 {
		limit := int64(q.Limit)
		query.Limit = &limit
	}
	offset := int64(q.Offset)
	query.Offset = &offset
	options := &generated.ListProviderActionsRequestOptions{Query: query}
	resp, err := c.doGeneratedRequestWithHTTPClient(ctx, http.MethodGet, "/api/v1/provider-actions", options, c.httpClient, maxMessageTagErrorBodyBytes)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	return decodeMessageTagResponse[emailtags.ActionList](resp, "provider actions", func(err error) error { return err })
}

func validateActionReceipt(key string, r *emailtags.Receipt) error {
	if key != "" && (r == nil || r.Key != strings.TrimSpace(key) || r.Status != emailtags.Applied) {
		return emailtags.Failure("remote_unknown", "Missing or inconsistent write receipt; check provider-actions before retrying", nil, nil)
	}
	return nil
}
