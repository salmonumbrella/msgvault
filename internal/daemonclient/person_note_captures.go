package daemonclient

import (
	"context"
	"errors"

	apiclient "go.kenn.io/msgvault/pkg/client"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func (c *Client) CaptureDayEntry(ctx context.Context, entry, person int64) (generated.NoteCapture, error) {
	resp, err := APIResponse(c, func(api *apiclient.Client) (*generated.CaptureDayEntryResp, error) {
		return api.CaptureDayEntryWithResponse(ctx, &generated.CaptureDayEntryRequestOptions{
			PathParams: &generated.CaptureDayEntryPath{ID: entry}, Body: &generated.CaptureDayEntryRequest{PersonID: person},
		})
	})
	if err != nil {
		return generated.NoteCapture{}, err
	}
	if resp.JSON200 == nil {
		return generated.NoteCapture{}, errors.New("empty note capture response")
	}
	return *resp.JSON200, nil
}

func (c *Client) DecideNoteCapture(ctx context.Context, id int64, decisions []generated.NoteCaptureDecision) (generated.NoteCapture, error) {
	resp, err := APIResponse(c, func(api *apiclient.Client) (*generated.DecideNoteCaptureResp, error) {
		return api.DecideNoteCaptureWithResponse(ctx, &generated.DecideNoteCaptureRequestOptions{
			PathParams: &generated.DecideNoteCapturePath{ID: id}, Body: &generated.DecideNoteCaptureRequest{Decisions: decisions},
		})
	})
	if err != nil {
		return generated.NoteCapture{}, err
	}
	if resp.JSON200 == nil {
		return generated.NoteCapture{}, errors.New("empty note decision response")
	}
	return *resp.JSON200, nil
}

func (c *Client) ListPersonNoteCaptures(ctx context.Context, person int64, status string) (generated.NoteCapturesResponse, error) {
	resp, err := APIResponse(c, func(api *apiclient.Client) (*generated.ListPersonNoteCapturesResp, error) {
		return api.ListPersonNoteCapturesWithResponse(ctx, &generated.ListPersonNoteCapturesRequestOptions{
			PathParams: &generated.ListPersonNoteCapturesPath{ID: person},
			Query:      &generated.ListPersonNoteCapturesQuery{Status: optionalString(status)},
		})
	})
	if err != nil {
		return generated.NoteCapturesResponse{}, err
	}
	if resp.JSON200 == nil {
		return generated.NoteCapturesResponse{}, errors.New("empty note captures response")
	}
	return *resp.JSON200, nil
}
