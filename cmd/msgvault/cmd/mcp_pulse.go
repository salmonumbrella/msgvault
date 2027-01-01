package cmd

import (
	"context"
	"net/http"
	"slices"

	mcpserver "go.kenn.io/msgvault/internal/mcp"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func (b *daemonMCPOperations) getPulse(ctx context.Context) (*mcpserver.OperationResult, error) {
	result, err := readMCPOperationJSONWithClassifier[generated.PulseResponse](ctx, b.client, http.MethodGet, "/api/v1/pulse", nil, func(code string) bool {
		return code == "pulse_unavailable" || code == "directory_unavailable" || code == "directory_projection_stale" ||
			code == "person_profile_failed" || code == "query_timeout" || code == "query_canceled"
	}, http.StatusOK)
	pulse, ok := result.Output.(generated.PulseResponse)
	if err != nil || !ok {
		return result, err
	}
	pulse.People = pulse.People[:min(10, len(pulse.People))]
	pulse.PeopleNextCursor = nil

	// The oldest 200 loops can include questions waiting on someone else.
	result, err = readMCPLoopJSON[generated.LoopListResponse](ctx, b.client, http.MethodGet, "/api/v1/loops",
		&generated.ListLoopsRequestOptions{Query: &generated.ListLoopsQuery{Limit: new(int64(200))}})
	replies, ok := result.Output.(generated.LoopListResponse)
	if err != nil || !ok {
		return result, err
	}
	replies.Items = slices.DeleteFunc(replies.Items, func(item generated.LoopItem) bool { return item.Kind != "reply_owed" })
	replies.Truncated = replies.Truncated || len(replies.Items) > 10
	replies.Items = replies.Items[:min(10, len(replies.Items))]
	replies.NextCursor = nil
	replies.Commitments = nil
	replies.CommitmentsTruncated = nil

	result, err = readMCPOperationJSONWithClassifier[generated.PersonRemindersResponse](ctx, b.client, http.MethodGet, "/api/v1/reminders",
		&generated.ListRemindersRequestOptions{Query: &generated.ListRemindersQuery{DueOnOrBefore: &pulse.Today, Limit: new(int64(21))}},
		func(code string) bool {
			return code == "service_unavailable" || code == "internal_error" || code == "query_timeout" || code == "query_canceled"
		}, http.StatusOK)
	page, ok := result.Output.(generated.PersonRemindersResponse)
	if err != nil || !ok {
		return result, err
	}
	return &mcpserver.OperationResult{Output: mcpserver.PulseBriefing{
		PulseResponse: pulse, Replies: replies,
		Reminders: page.Reminders[:min(20, len(page.Reminders))], RemindersTruncated: len(page.Reminders) > 20,
	}}, nil
}
