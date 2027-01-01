package daemonclient

import (
	"context"
	"errors"
	"net/http"

	apiclient "go.kenn.io/msgvault/pkg/client"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func (c *Client) CreatePersonReminder(ctx context.Context, personID int64, text string) (generated.PersonReminder, error) {
	resp, err := APIResponseWithStatuses(c, []int{http.StatusCreated}, func(api *apiclient.Client) (*generated.CreatePersonReminderResp, error) {
		return api.CreatePersonReminderWithResponse(ctx, &generated.CreatePersonReminderRequestOptions{
			PathParams: &generated.CreatePersonReminderPath{ID: personID}, Body: &generated.CreatePersonReminderRequest{Text: &text},
		})
	})
	if err != nil {
		return generated.PersonReminder{}, err
	}
	if resp.JSON201 == nil {
		return generated.PersonReminder{}, errors.New("empty create reminder response")
	}
	return *resp.JSON201, nil
}

func (c *Client) ListReminders(ctx context.Context, q generated.ListRemindersQuery) (generated.PersonRemindersResponse, error) {
	resp, err := APIResponse(c, func(api *apiclient.Client) (*generated.ListRemindersResp, error) {
		return api.ListRemindersWithResponse(ctx, &generated.ListRemindersRequestOptions{Query: &q})
	})
	if err != nil {
		return generated.PersonRemindersResponse{}, err
	}
	if resp.JSON200 == nil {
		return generated.PersonRemindersResponse{}, errors.New("empty list reminders response")
	}
	return *resp.JSON200, nil
}

func (c *Client) CompleteReminder(ctx context.Context, id int64) (generated.PersonReminder, error) {
	resp, err := APIResponse(c, func(api *apiclient.Client) (*generated.CompleteReminderResp, error) {
		return api.CompleteReminderWithResponse(ctx, &generated.CompleteReminderRequestOptions{PathParams: &generated.CompleteReminderPath{ID: id}})
	})
	if err != nil {
		return generated.PersonReminder{}, err
	}
	if resp.JSON200 == nil {
		return generated.PersonReminder{}, errors.New("empty complete reminder response")
	}
	return *resp.JSON200, nil
}
