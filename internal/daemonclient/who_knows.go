package daemonclient

import (
	"context"
	"errors"

	apiclient "go.kenn.io/msgvault/pkg/client"
	"go.kenn.io/msgvault/pkg/client/generated"
)

// FindWhoKnows preserves both the daemon's JSON and its typed rendering data.
func (c *Client) FindWhoKnows(ctx context.Context, query generated.FindPeopleWhoKnowQuery) (*generated.FindPeopleWhoKnowResp, error) {
	response, err := APIResponse(c, func(client *apiclient.Client) (*generated.FindPeopleWhoKnowResp, error) {
		return client.FindPeopleWhoKnowWithResponse(ctx, &generated.FindPeopleWhoKnowRequestOptions{Query: &query})
	})
	// Older daemons match /people/who-knows as /people/{id}.
	if apiErr, ok := errors.AsType[*APIError](err); ok && apiErr.Code == "invalid_person_id" {
		return nil, errors.New("the msgvault daemon does not support who-knows; update and restart the daemon")
	}
	return response, err
}
