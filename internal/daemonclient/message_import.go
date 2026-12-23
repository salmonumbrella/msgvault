package daemonclient

import (
	"context"

	"go.kenn.io/msgvault/internal/messageimport"
	"go.kenn.io/msgvault/pkg/client/generated"
)

// ImportMessage sends one message, retrying busy and rate-limited requests.
func (c *Client) ImportMessage(ctx context.Context, req messageimport.Request) (generated.MessageImportResponse, error) {
	return sendRecorder[generated.MessageImportResponse](ctx, c, "/api/v1/import/message", req, recorderErrors{
		"message", messageimport.ErrMalformedRequest, messageimport.ErrRequestTooLarge, messageimport.ErrValidation,
	})
}
