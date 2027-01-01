package cmd

import (
	"context"
	"net/http"

	"go.kenn.io/msgvault/internal/loops"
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

	const replyLimit = 10
	owed := make([]generated.LoopItem, 0, replyLimit+1)
	query := &generated.ListLoopsQuery{Limit: new(int64(loops.MaxLimit))}
	var replies generated.LoopListResponse
	for {
		result, err = readMCPArchivePageJSON[generated.LoopListResponse](ctx, b.client, "/api/v1/loops",
			&generated.ListLoopsRequestOptions{Query: query}, loopRefusal)
		replies, ok = result.Output.(generated.LoopListResponse)
		if err != nil || !ok {
			return result, err
		}
		for _, item := range replies.Items {
			if item.Kind == loops.ReplyOwed {
				owed = append(owed, item)
				if len(owed) > replyLimit {
					break
				}
			}
		}
		// Paging incomplete coverage would repeat the history scan on every page.
		if len(owed) > replyLimit || replies.CoverageIncomplete || replies.NextCursor == nil {
			break
		}
		query.Cursor = replies.NextCursor
	}
	replies.Truncated = replies.Truncated || len(owed) > replyLimit
	replies.Items = owed[:min(replyLimit, len(owed))]
	replies.NextCursor = nil
	replies.Commitments = nil
	replies.CommitmentsTruncated = nil

	result, err = readMCPOperationJSONWithClassifier[generated.PersonRemindersResponse](ctx, b.client, http.MethodGet, "/api/v1/reminders",
		&generated.ListRemindersRequestOptions{Query: &generated.ListRemindersQuery{DueOnOrBefore: &pulse.Today, Limit: new(int64(21))}},
		func(code string) bool {
			return code == "service_unavailable" || code == "query_timeout" || code == "query_canceled"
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
