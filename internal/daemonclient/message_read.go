package daemonclient

import (
	"context"
	"fmt"
	"net/http"

	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/pkg/client/generated"
)

// MarkMessageRead sets the desired state without retrying an uncertain write.
func (c *Client) MarkMessageRead(ctx context.Context, id int64, change emailtags.ReadChange) (*emailtags.ReadResult, error) {
	if change.Read == nil || change.All && !*change.Read {
		return nil, emailtags.Failure("invalid_request", "read is required and all requires read=true", nil, nil)
	}
	options := &generated.MarkMessageReadRequestOptions{Body: &generated.MarkMessageReadBody{Read: *change.Read, DryRun: &change.DryRun, All: &change.All}}
	resp, err := c.doGeneratedRequestWithHTTPClient(ctx, http.MethodPost, fmt.Sprintf("/api/v1/messages/%d/read", id), options, c.httpClient, maxMessageTagErrorBodyBytes)
	if err != nil {
		return nil, readResponseError(change, err)
	}
	defer func() { _ = resp.Body.Close() }()
	return decodeMessageTagResponse[emailtags.ReadResult](resp, "read", func(err error) error { return readResponseError(change, err) })
}

func readResponseError(change emailtags.ReadChange, cause error) error {
	return messageWriteResponseError(!change.DryRun, "read state update outcome is unknown; retry the desired state", cause)
}
