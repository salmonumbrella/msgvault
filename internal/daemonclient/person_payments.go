package daemonclient

import (
	"context"
	"errors"

	apiclient "go.kenn.io/msgvault/pkg/client"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func (c *Client) ListPersonPayments(ctx context.Context, personID int64) (*generated.PersonPaymentList, error) {
	resp, err := APIResponse(c, func(client *apiclient.Client) (*generated.ListPersonPaymentsResp, error) {
		return client.ListPersonPaymentsWithResponse(ctx, &generated.ListPersonPaymentsRequestOptions{
			PathParams: &generated.ListPersonPaymentsPath{ID: personID},
		})
	})
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, errors.New("empty payment response")
	}
	return resp.JSON200, nil
}

func (c *Client) AddPersonPayment(ctx context.Context, personID int64, input generated.PersonPaymentInput) (*generated.PersonPaymentResult, error) {
	resp, err := APIResponse(c, func(client *apiclient.Client) (*generated.AddPersonPaymentResp, error) {
		return client.AddPersonPaymentWithResponse(ctx, &generated.AddPersonPaymentRequestOptions{
			PathParams: &generated.AddPersonPaymentPath{ID: personID}, Body: &input,
		})
	})
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, errors.New("empty payment response")
	}
	return resp.JSON200, nil
}

func (c *Client) EditPersonPayment(ctx context.Context, personID, versionID int64, input generated.PersonPaymentInput) (*generated.PersonPaymentResult, error) {
	resp, err := APIResponse(c, func(client *apiclient.Client) (*generated.EditPersonPaymentResp, error) {
		return client.EditPersonPaymentWithResponse(ctx, &generated.EditPersonPaymentRequestOptions{
			PathParams: &generated.EditPersonPaymentPath{ID: personID, VersionID: versionID}, Body: &input,
		})
	})
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, errors.New("empty payment response")
	}
	return resp.JSON200, nil
}

func (c *Client) RetirePersonPayment(ctx context.Context, personID, versionID int64) (*generated.PersonPaymentResult, error) {
	resp, err := APIResponse(c, func(client *apiclient.Client) (*generated.RetirePersonPaymentResp, error) {
		return client.RetirePersonPaymentWithResponse(ctx, &generated.RetirePersonPaymentRequestOptions{
			PathParams: &generated.RetirePersonPaymentPath{ID: personID, VersionID: versionID},
		})
	})
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, errors.New("empty payment response")
	}
	return resp.JSON200, nil
}
