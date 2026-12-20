package daemonclient

import (
	"context"
	"encoding/json/v2"

	"go.kenn.io/msgvault/internal/identifiers"
	apiclient "go.kenn.io/msgvault/pkg/client"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func (c *Client) IdentifierHistoryContext(ctx context.Context, messageID, personID int64, kind string) (identifiers.History, error) {
	resp, err := APIResponse(c, func(client *apiclient.Client) (*generated.GetIdentifierHistoryResp, error) {
		return client.GetIdentifierHistoryWithResponse(ctx, &generated.GetIdentifierHistoryRequestOptions{Query: &generated.GetIdentifierHistoryQuery{MessageID: optionalPositiveInt64Value(messageID), PersonID: optionalPositiveInt64Value(personID), Kind: (*generated.GetIdentifierHistoryQueryKind)(optionalString(kind))}})
	})
	var history identifiers.History
	if err != nil {
		return history, err
	}
	err = json.Unmarshal(resp.Body, &history)
	return history, err
}
func (c *Client) ReviewIdentifierContext(ctx context.Context, id int64, evidence, decision string) error {
	_, err := APIResponse(c, func(client *apiclient.Client) (*generated.ReviewIdentifierResp, error) {
		return client.ReviewIdentifierWithResponse(ctx, &generated.ReviewIdentifierRequestOptions{Body: &generated.ReviewIdentifierBody{MessageID: id, Evidence: evidence, Decision: generated.IdentifierReviewDecision(decision)}})
	})
	return err
}
func (c *Client) BackfillIdentifiersContext(ctx context.Context) (bool, error) {
	resp, err := APIResponse(c, func(client *apiclient.Client) (*generated.BackfillIdentifiersResp, error) {
		return client.BackfillIdentifiersWithResponse(ctx)
	})
	if err != nil {
		return false, err
	}
	return resp.JSON200.More, nil
}

func identifierChangesFromGenerated(changes []generated.IdentifierChange) []identifiers.Change {
	if len(changes) == 0 {
		return nil
	}
	out := make([]identifiers.Change, 0, len(changes))
	for _, c := range changes {
		change := identifiers.Change{Evidence: c.Evidence, NearDomain: stringValue(c.NearDomain), Observation: identifiers.Observation{MessageID: c.MessageID, Date: c.Date, Claim: identifiers.Claim{Kind: c.Kind, Value: c.Value}}}
		for _, p := range c.Previous {
			change.Previous = append(change.Previous, identifiers.Observation{MessageID: p.MessageID, Date: p.Date, Claim: identifiers.Claim{Kind: p.Kind, Value: p.Value}})
		}
		out = append(out, change)
	}
	return out
}
