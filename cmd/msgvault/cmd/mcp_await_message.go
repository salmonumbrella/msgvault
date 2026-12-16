package cmd

import (
	"context"
	"errors"
	"net/http"
	"time"

	"go.kenn.io/msgvault/internal/apiprotocol"
	"go.kenn.io/msgvault/internal/daemonclient"
	mcpserver "go.kenn.io/msgvault/internal/mcp"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func supportsAwaitMessage(health *generated.HealthResponse) bool {
	return health != nil && health.APISchemaVersion != nil && apiprotocol.SupportsChangesArrivals(*health.APISchemaVersion)
}

type awaitMessageArguments struct {
	Cursor           string  `json:"cursor"`
	PersonID         *int64  `json:"person_id"`
	ReplyToMessageID *int64  `json:"reply_to_message_id"`
	SourceIDs        []int64 `json:"source_ids"`
	ConversationIDs  []int64 `json:"conversation_ids"`
	TimeoutSeconds   *int64  `json:"timeout_seconds"`
}

func (b *daemonMCPOperations) awaitMessage(ctx context.Context, args map[string]any) (*mcpserver.OperationResult, error) {
	input, err := decodeMCPOperationArguments[awaitMessageArguments](args)
	if err != nil || input.TimeoutSeconds != nil && (*input.TimeoutSeconds < 1 || *input.TimeoutSeconds > 60) {
		return operationFailure(invalidArguments, false), nil
	}
	remaining := int64(30)
	if input.TimeoutSeconds != nil {
		remaining = *input.TimeoutSeconds
	}
	health, err := b.client.Health(ctx)
	if err != nil {
		if apiErr, ok := errors.AsType[*daemonclient.APIError](err); ok && apiErr.Status == http.StatusUnauthorized {
			return operationFailure("unauthorized", false), nil
		}
		return mcpRequestFailure(err, false), err
	}
	if !supportsAwaitMessage(health) {
		return operationFailure("operation_not_supported", false), nil
	}

	detail := func(id int64) (*mcpserver.OperationResult, error) {
		return readMCPArchivePageJSON[generated.MessageDetail](ctx, b.client, "/api/v1/messages/{id}", &generated.GetMessageRequestOptions{PathParams: &generated.GetMessagePath{ID: id}}, b.changesRefusal)
	}
	if input.ReplyToMessageID != nil {
		if *input.ReplyToMessageID <= 0 {
			return operationFailure(invalidArguments, false), nil
		}
		if parent, err := detail(*input.ReplyToMessageID); err != nil || parent.IsError {
			return parent, err
		}
	}
	query := &generated.ListChangedMessagesQuery{
		Arrivals: new(true), Limit: new(int64(1)), SourceID: input.SourceIDs, ConversationID: input.ConversationIDs,
		PersonID: input.PersonID, ReplyToMessageID: input.ReplyToMessageID,
	}
	if input.Cursor == "" {
		query.Start = new(generated.Now)
	} else {
		query.Cursor = &input.Cursor
	}
	// CLI clients may have no transport timeout. Keep each request below
	// the delegated request timeout and carry the exact cursor between chunks.
	deadline := time.Now().Add(time.Duration(remaining) * time.Second)
	output := mcpserver.AwaitMessageResult{Status: "timeout"}
	for remaining > 0 {
		chunk := min(remaining, 20)
		query.WaitSeconds = &chunk
		result, err := readMCPArchivePageJSON[generated.ChangesResponse](ctx, b.client, "/api/v1/messages/changes", &generated.ListChangedMessagesRequestOptions{Query: query}, b.changesRefusal)
		if err != nil || result.IsError {
			return result, err
		}
		page := result.Output.(generated.ChangesResponse)
		if page.NextCursor == "" {
			return invalidOperationResponse(false), nil
		}
		output.Cursor = page.NextCursor
		output.NotLiveSourceIDs = append([]int64{}, page.NotLiveSourceIds...)
		query.Start, query.Cursor = nil, &output.Cursor
		if len(page.Messages) > 0 {
			message, err := detail(page.Messages[0].ID)
			if err != nil {
				return message, err
			}
			if message.IsError {
				if failure, ok := message.Output.(operationFailureOutput); !ok || failure.Error != "not_found" {
					return message, nil
				}
			} else if m := message.Output.(generated.MessageDetail); m.DeletedAt == nil {
				output.Status, output.Message = "message", &m
				break
			}
			// A deletion between the feed and detail reads consumed this row.
			// Continue at its cursor without dropping any later match.
		} else if page.NotLive != nil && *page.NotLive {
			output.Status = "not_live"
			break
		} else {
			remaining -= chunk
		}
		remaining = min(remaining, int64((time.Until(deadline)+time.Second-1)/time.Second))
	}
	return &mcpserver.OperationResult{Output: output}, nil
}
