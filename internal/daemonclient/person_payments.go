package daemonclient

import (
	"context"
	"net/http"

	apiclient "go.kenn.io/msgvault/pkg/client"
	"go.kenn.io/msgvault/pkg/client/generated"
)

// The payment methods return the daemon's JSON response unchanged; the CLI
// prints it as is.

func (c *Client) ListPersonPayments(ctx context.Context, personID int64) ([]byte, error) {
	r, err := APIResponse(c, func(api *apiclient.Client) (*generated.ListPersonPaymentsResp, error) {
		return api.ListPersonPaymentsWithResponse(ctx, &generated.ListPersonPaymentsRequestOptions{
			PathParams: &generated.ListPersonPaymentsPath{ID: personID},
		})
	})
	if err != nil {
		return nil, err
	}
	return r.Body, nil
}

func (c *Client) AddPersonPayment(ctx context.Context, personID int64, body *generated.PersonPaymentInput) ([]byte, error) {
	r, err := APIResponseWithStatuses(c, []int{http.StatusCreated}, func(api *apiclient.Client) (*generated.AddPersonPaymentResp, error) {
		return api.AddPersonPaymentWithResponse(ctx, &generated.AddPersonPaymentRequestOptions{
			PathParams: &generated.AddPersonPaymentPath{ID: personID}, Body: body,
		})
	})
	if err != nil {
		return nil, err
	}
	return r.Body, nil
}

func (c *Client) EditPersonPayment(ctx context.Context, personID, versionID int64, body *generated.PersonPaymentInput) ([]byte, error) {
	r, err := APIResponse(c, func(api *apiclient.Client) (*generated.EditPersonPaymentResp, error) {
		return api.EditPersonPaymentWithResponse(ctx, &generated.EditPersonPaymentRequestOptions{
			PathParams: &generated.EditPersonPaymentPath{ID: personID, VersionID: versionID}, Body: body,
		})
	})
	if err != nil {
		return nil, err
	}
	return r.Body, nil
}

func (c *Client) RetirePersonPayment(ctx context.Context, personID, versionID int64) ([]byte, error) {
	r, err := APIResponse(c, func(api *apiclient.Client) (*generated.RetirePersonPaymentResp, error) {
		return api.RetirePersonPaymentWithResponse(ctx, &generated.RetirePersonPaymentRequestOptions{
			PathParams: &generated.RetirePersonPaymentPath{ID: personID, VersionID: versionID},
		})
	})
	if err != nil {
		return nil, err
	}
	return r.Body, nil
}
