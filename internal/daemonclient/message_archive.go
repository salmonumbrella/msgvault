package daemonclient

import (
	"context"
	"fmt"
	"net/http"

	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/pkg/client/generated"
)

// ArchiveMessage sets the desired state without retrying an uncertain write.
func (c *Client) ArchiveMessage(ctx context.Context, id int64, change emailtags.ArchiveChange) (*emailtags.ArchiveResult, error) {
	if change.Archived == nil {
		return nil, emailtags.Failure("invalid_request", "archived must be true or false", nil, nil)
	}
	if err := c.requireActionKeySupport(ctx, change.ActionKey); err != nil {
		return nil, err
	}
	options := &generated.ArchiveMessageRequestOptions{Body: &generated.ArchiveMessageBody{ActionKey: optionalString(change.ActionKey), Archived: *change.Archived, DryRun: &change.DryRun, WholeChat: &change.WholeChat}}
	resp, err := c.doGeneratedRequestWithHTTPClient(ctx, http.MethodPost, fmt.Sprintf("/api/v1/messages/%d/archive", id), options, c.httpClient, maxMessageTagErrorBodyBytes)
	if err != nil {
		return nil, archiveResponseError(change, err)
	}
	defer func() { _ = resp.Body.Close() }()
	result, err := decodeMessageTagResponse[emailtags.ArchiveResult](resp, "archive", func(err error) error { return archiveResponseError(change, err) })
	if err == nil && !change.DryRun {
		err = validateActionReceipt(change.ActionKey, result.Receipt)
	}
	return result, err
}

func archiveResponseError(change emailtags.ArchiveChange, cause error) error {
	return messageWriteResponseError(!change.DryRun, "archive update outcome is unknown; read current tags or check provider-actions for this message", cause)
}
