package daemonclient

import (
	"context"
	"errors"

	apiclient "go.kenn.io/msgvault/pkg/client"
	"go.kenn.io/msgvault/pkg/client/generated"
)

// FindWhoKnows preserves both the daemon's JSON and its typed rendering data.
func (c *Client) FindWhoKnows(ctx context.Context, query generated.FindPeopleWhoKnowQuery) (*generated.FindPeopleWhoKnowResp, error) {
	response, err := APIResponseWithNotFound(c, func(client *apiclient.Client) (*generated.FindPeopleWhoKnowResp, error) {
		return client.FindPeopleWhoKnowWithResponse(ctx, &generated.FindPeopleWhoKnowRequestOptions{Query: &query})
	}, func(*generated.FindPeopleWhoKnowResp) error {
		// No matches is a successful response with empty lists.
		return errors.New("the msgvault daemon does not support who-knows; update and restart the daemon")
	})
	if err != nil {
		return nil, err
	}
	if response.JSON200 == nil || len(response.Body) == 0 {
		return nil, errors.New("the msgvault daemon returned an empty who-knows response")
	}
	return response, nil
}
