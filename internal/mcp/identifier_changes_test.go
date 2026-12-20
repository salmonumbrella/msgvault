package mcp

import (
	"context"
	"errors"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/identifiers"
)

type previewRunner struct {
	draftTestRunner

	review   identifiers.DraftReview
	failure  error
	previews int
}

func (r *previewRunner) PreviewDraftIdentifiers(context.Context, DraftCommandRequest) (identifiers.DraftReview, error) {
	r.previews++
	return r.review, r.failure
}

func TestIdentifierDraftConsent(t *testing.T) {
	for _, mode := range []string{"off", "validate", "incomplete", "approve", "decline", "stale", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			runner := &previewRunner{review: identifiers.DraftReview{Pending: true, Token: strings.Repeat("a", 64)}}
			runner.result.Stdout = `{"draft_id":"d1","revision":2}`
			if mode == "incomplete" {
				runner.review.Pending = false
				runner.review.Incomplete = true
			}
			if mode == "unavailable" {
				runner.failure = errors.New("offline")
			}
			session := draftConfirmationSession(t, ServeOptions{Identifiers: &identifierFixture{}, Drafts: runner, DraftCommands: []string{"draft-reply"}, ConfirmSensitiveDrafts: mode != "off"})
			args := map[string]any{"message_id": 5, "body": "Thanks."}
			if mode == "validate" {
				args["validate_only"] = true
			}
			params := &sdkmcp.CallToolParams{Name: ToolDraftReply, Arguments: args}
			result, err := session.CallTool(t.Context(), params)
			require.NoError(t, err)
			switch mode {
			case "off", "validate":
				assert.Zero(t, runner.previews)
				assert.Equal(t, 1, runner.calls)
				assert.False(t, result.NeedsInput())
			case "unavailable":
				require.True(t, result.IsError)
				require.Len(t, result.Content, 1)
				content, ok := result.Content[0].(*sdkmcp.TextContent)
				require.True(t, ok)
				assert.Equal(t, "Cannot verify pending identifier changes. Draft was not written.", content.Text)
				assert.Zero(t, runner.calls)
			default:
				require.True(t, result.NeedsInput())
				assert.Zero(t, runner.calls)
				if mode == "stale" {
					runner.review.Token = strings.Repeat("b", 64)
				}
				params.RequestState = result.RequestState
				params.InputResponses = sdkmcp.InputResponseMap{"confirm": &sdkmcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": mode != "decline"}}}
				result, err = session.CallTool(t.Context(), params)
				require.NoError(t, err)
				if mode == "approve" || mode == "incomplete" {
					assert.False(t, result.IsError)
					assert.Equal(t, 1, runner.calls)
					assert.Equal(t, runner.review.Token, runner.request.IdentifierReview)
				} else {
					assert.True(t, result.IsError)
					assert.Zero(t, runner.calls)
				}
			}
		})
	}
}

type identifierLookup struct {
	messageID, personID int64
	kind                string
}

type identifierApproval struct {
	messageID          int64
	evidence, decision string
}

type identifierFixture struct {
	lookups   []identifierLookup
	decisions []identifierApproval
	pages     int
	pending   []identifiers.Change
}

func (f *identifierFixture) IdentifierHistoryContext(_ context.Context, messageID, personID int64, kind string) (identifiers.History, error) {
	f.lookups = append(f.lookups, identifierLookup{messageID, personID, kind})
	return identifiers.History{Values: []identifiers.Value{}, Pending: f.pending}, nil
}
func (f *identifierFixture) ReviewIdentifierContext(_ context.Context, id int64, evidence, decision string) error {
	f.decisions = append(f.decisions, identifierApproval{id, evidence, decision})
	return nil
}
func (f *identifierFixture) BackfillIdentifiersContext(context.Context) (bool, error) {
	f.pages++
	return f.pages < 3, nil
}

func TestIdentifierBackfillConsent(t *testing.T) {
	backend := &identifierFixture{}
	session := draftConfirmationSession(t, ServeOptions{Identifiers: backend})
	params := &sdkmcp.CallToolParams{Name: ToolBackfillIdentifiers, Arguments: map[string]any{}}
	result, err := session.CallTool(t.Context(), params)
	require.NoError(t, err)
	require.True(t, result.NeedsInput())
	require.Zero(t, backend.pages)
	params.RequestState = result.RequestState
	params.InputResponses = sdkmcp.InputResponseMap{"confirm": &sdkmcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}}
	params.SetProgressToken("index")
	result, err = session.CallTool(t.Context(), params)
	require.NoError(t, err)
	require.False(t, result.IsError, "%v", result.Content)
	require.False(t, result.NeedsInput())
	assert.Equal(t, 3, backend.pages)
}

func TestIdentifierBackfillCancellation(t *testing.T) {
	backend := &identifierFixture{}
	h := handlers{identifiers: backend}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := h.indexIdentifierPages(ctx, func(page float64, _ string) error {
		assert.InDelta(t, 1.0, page, 0)
		cancel()
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 1, backend.pages)
}

func TestIdentifierDelegatedDraft(t *testing.T) {
	runner := &previewRunner{failure: errors.New("owner only")}
	runner.result.Stdout = `{"draft_id":"d1","revision":2}`
	session := draftConfirmationSession(t, ServeOptions{
		Drafts: runner, DraftCommands: []string{"draft-reply"},
		DelegatedOnly: true, ConfirmSensitiveDrafts: true,
	})
	params := &sdkmcp.CallToolParams{Name: ToolDraftReply, Arguments: map[string]any{"message_id": 5, "body": "Thanks"}}
	result, err := session.CallTool(t.Context(), params)
	require.NoError(t, err)
	require.False(t, result.IsError || result.NeedsInput())
	require.Equal(t, 1, runner.calls)
	params.Arguments = map[string]any{"message_id": 5, "body": "4111111111111111"}
	result, err = session.CallTool(t.Context(), params)
	require.NoError(t, err)
	require.True(t, result.NeedsInput())
	require.Equal(t, 1, runner.calls)
	params.RequestState = result.RequestState
	params.InputResponses = sdkmcp.InputResponseMap{"confirm": &sdkmcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}}
	result, err = session.CallTool(t.Context(), params)
	require.NoError(t, err)
	require.False(t, result.IsError)
	assert.Equal(t, 2, runner.calls)
	assert.Zero(t, runner.previews)
	assert.Empty(t, runner.request.IdentifierReview)
}

func TestIdentifierReviewDistinguishesAccounts(t *testing.T) {
	backend := &identifierFixture{}
	for i, value := range []string{"10001234", "20001234"} {
		backend.pending = append(backend.pending, identifiers.Change{
			MessageID: 5, Kind: "account", Value: value, Previous: []identifiers.Observation{},
			Evidence: strings.Repeat([]string{"a", "b"}[i], 64),
		})
	}
	session := draftConfirmationSession(t, ServeOptions{Identifiers: backend})
	read, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: ToolIdentifierHistory, Arguments: map[string]any{"message_id": 5}})
	require.NoError(t, err)
	require.False(t, read.IsError, "%v", read.Content)
	require.Equal(t, []identifierLookup{{messageID: 5}}, backend.lookups)
	history := task5StructuredAs[identifiers.History](t, read)
	require.Len(t, history.Pending, 2)
	for i, c := range history.Pending {
		require.Equal(t, backend.pending[i].Value, c.Value)
		require.Equal(t, backend.pending[i].Evidence, c.Evidence)
		decision := []string{"acknowledge", "dismiss"}[i]
		params := &sdkmcp.CallToolParams{Name: ToolReviewIdentifier, Arguments: map[string]any{
			"message_id": c.MessageID, "evidence": c.Evidence, "decision": decision,
		}}
		result, err := session.CallTool(t.Context(), params)
		require.NoError(t, err)
		require.True(t, result.NeedsInput(), "%v", result.Content)
		require.Len(t, backend.decisions, i)
		prompt, ok := result.InputRequests["confirm"].(*sdkmcp.ElicitParams)
		require.True(t, ok)
		assert.Contains(t, prompt.Message, "ending 1234")
		assert.Contains(t, prompt.Message, c.Evidence[:12])
		assert.NotContains(t, prompt.Message, c.Value)
		params.RequestState = result.RequestState
		params.InputResponses = sdkmcp.InputResponseMap{"confirm": &sdkmcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}}
		result, err = session.CallTool(t.Context(), params)
		require.NoError(t, err)
		require.False(t, result.IsError, "%v", result.Content)
		require.Len(t, backend.decisions, i+1)
		assert.Equal(t, identifierApproval{5, c.Evidence, decision}, backend.decisions[i])
	}
	for _, lookup := range backend.lookups {
		assert.Equal(t, identifierLookup{messageID: 5}, lookup)
	}
}
