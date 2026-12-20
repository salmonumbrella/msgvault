package mcp

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/query/querytest"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func TestDeletionSelectionToolsFollowStageDeletion(t *testing.T) {
	supported := []string{toolExploreDeletionSelection, operationPreflightDeletionSelection, operationStageDeletionSelection}
	for _, tc := range []struct {
		name         string
		capabilities []string
		allowWrites  bool
		available    bool
	}{
		{"supported with writes", supported, true, true},
		{"read-only session", supported, false, false},
		{"daemon without selection staging", nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools := toolsByName(t, rawListTools(t, ServeOptions{Operations: operationalTestBackend{}, OperationCapabilities: tc.capabilities}, tc.allowWrites))
			assert.NotContains(t, tools, operationPreflightDeletionSelection)
			assert.NotContains(t, tools, operationStageDeletionSelection)
			if !tc.available {
				assert.NotContains(t, tools, toolExploreDeletionSelection)
				assert.NotContains(t, tools, toolPreviewBulkAction)
				if stage, ok := tools[ToolStageDeletion]; ok {
					assert.NotContains(t, toolPropertyNames(t, stage), "selection")
				}
				return
			}
			assert.Contains(t, tools, toolExploreDeletionSelection)
			require.Contains(t, tools, toolPreviewBulkAction)
			preview := tools[toolPreviewBulkAction]
			assert.ElementsMatch(t, []string{"action", "selection"}, toolPropertyNames(t, preview))
			assert.Subset(t, preview["annotations"], map[string]any{"readOnlyHint": true})
			require.Contains(t, tools, ToolStageDeletion)
			assert.Contains(t, toolPropertyNames(t, tools[ToolStageDeletion]), "selection")
			assert.NotContains(t, toolPropertyNames(t, tools[ToolStageDeletion]), "operation_token")
		})
	}
}

type recordingOperations struct {
	names   []string
	args    []map[string]any
	results []*OperationResult
}

func (r *recordingOperations) ExecuteOperation(_ context.Context, name string, args map[string]any) (*OperationResult, error) {
	r.names = append(r.names, name)
	r.args = append(r.args, args)
	if len(r.results) > 0 {
		result := r.results[0]
		r.results = r.results[1:]
		return result, nil
	}
	return &OperationResult{IsError: true, Output: map[string]any{"error": "unexpected_call"}}, nil
}

func (*recordingOperations) OperationDisclosure(context.Context, string, map[string]any) (string, error) {
	return "", nil
}

func TestStageDeletionSelectionRefusesAmbiguousInputBeforeDaemon(t *testing.T) {
	backend := &recordingOperations{}
	h := &handlers{deletionSelections: backend}
	selection := map[string]any{"mode": "all_matching", "predicate": map[string]any{}, "cache_revision": "revision", "search_provenance": map[string]any{}}
	for _, args := range []map[string]any{
		{"selection": selection, "query": "from:sender@example.com"},
		{"selection": selection, "account": "owner@example.com"},
		{"selection": map[string]any{"mode": "all_matching", "operation_token": "token"}},
	} {
		result, err := h.stageDeletion(t.Context(), toolRequest{arguments: args})
		require.NoError(t, err)
		assert.True(t, result.isError)
	}
	assert.Empty(t, backend.names)

	result, err := (&handlers{}).stageDeletion(t.Context(), toolRequest{arguments: map[string]any{"selection": selection}})
	require.NoError(t, err)
	assert.True(t, result.isError)

	// A valid selection still cannot stage without a client to confirm it.
	account := "owner@example.com"
	matched := int64(1)
	backend.results = []*OperationResult{
		{Output: generated.ExplorePreflightResponse{Count: 1, DeletableCount: 1, OperationToken: "private-grant"}},
		{Output: generated.StageDeletionResponse{Account: &account, DryRun: true, MatchedCount: &matched, MessageCount: 1}},
	}
	result, err = h.stageDeletion(t.Context(), toolRequest{arguments: map[string]any{"selection": selection}})
	require.NoError(t, err)
	assert.True(t, result.isError)
	assert.Contains(t, result.text, "client confirmation is unavailable")
	assert.Equal(t, []string{operationPreflightDeletionSelection, operationStageDeletionSelection}, backend.names)
}

// Stateless HTTP before protocol 2026-07-28 cannot ask the client to confirm,
// so it keeps query and filter staging but offers no selection path.
func TestDeletionSelectionHiddenOnLegacyHTTP(t *testing.T) {
	opts := ServeOptions{
		Engine: &querytest.MockEngine{}, Operations: operationalTestBackend{},
		OperationCapabilities: []string{toolExploreDeletionSelection, operationPreflightDeletionSelection, operationStageDeletionSelection},
	}
	handler := newMCPHTTPServer(opts, HTTPOptions{AllowWrites: true}).Handler
	const version = "2025-11-25"
	recorder, initialized := task5LegacyHTTPPost(t, handler, "", fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":%q,"capabilities":{"elicitation":{"form":{}}},"clientInfo":{"name":"legacy-deletion","version":"1"}}}`, version))
	task3RequireSuccess(t, recorder, initialized)
	recorder, listed := task5LegacyHTTPPost(t, handler, version, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	task3RequireSuccess(t, recorder, listed)
	tools := toolsByName(t, toolMaps(t, listed.Result["tools"]))
	names := task3ToolNames(t, listed)
	assert.NotContains(t, names, toolExploreDeletionSelection)
	assert.NotContains(t, names, toolPreviewBulkAction)
	require.Contains(t, names, ToolStageDeletion)
	properties := toolPropertyNames(t, tools[ToolStageDeletion])
	assert.Contains(t, properties, "query")
	assert.NotContains(t, properties, "selection")
}

func toolMaps(t *testing.T, value any) []map[string]any {
	t.Helper()
	listed, ok := value.([]any)
	require.True(t, ok, "tools: %#v", value)
	tools := make([]map[string]any, 0, len(listed))
	for _, item := range listed {
		tool, ok := item.(map[string]any)
		require.True(t, ok)
		tools = append(tools, tool)
	}
	return tools
}

func TestPreviewBulkAction(t *testing.T) {
	account := "owner@example.com"
	one := int64(1)
	all := generated.ExploreSelection{
		Mode: "all_matching", CacheRevision: "rev",
		Predicate: generated.ExploreHTTPRequest{Filters: []generated.ExploreFilter{{Dimension: "source", Values: []string{"1"}}}},
	}
	explicit := all
	explicit.Mode = generated.ExploreSelectionModeExplicit
	explicit.RowKeys = []string{"source:1:message:first", "source:1:message:second"}
	explicit.Exclusions = []string{"source:1:message:second"}
	preflight := func(total, eligible int64) *OperationResult {
		return &OperationResult{Output: generated.ExplorePreflightResponse{Count: total, DeletableCount: eligible, OperationToken: "private-grant"}}
	}
	refusal := func(code string) *OperationResult {
		return &OperationResult{IsError: true, Output: map[string]any{"error": code, "operation_may_have_completed": false}}
	}
	for _, tc := range []struct {
		name           string
		selection      generated.ExploreSelection
		preflight, dry *OperationResult
		want           string
	}{
		{"mixed eligibility without optional totals", all, preflight(3, 2), &OperationResult{Output: generated.StageDeletionResponse{
			Account: &account, DryRun: true, MessageCount: 2, SampleGmailIds: []string{"first", "second"},
		}}, `{"account":"owner@example.com","matched_count":3,"would_stage_count":2,"skipped_count":1,"skip_reason":"Ineligible for source deletion","sample_message_ids":["first","second"]}`},
		{"explicit with exclusion", explicit, preflight(1, 1), &OperationResult{Output: generated.StageDeletionResponse{
			Account: &account, DryRun: true, MatchedCount: &one, MessageCount: 1, SampleGmailIds: []string{"first"},
		}}, `{"account":"owner@example.com","matched_count":1,"would_stage_count":1,"skipped_count":0,"sample_message_ids":["first"]}`},
		{"none eligible", all, preflight(3, 0), nil, `{"matched_count":3,"would_stage_count":0,"skipped_count":3,"skip_reason":"Ineligible for source deletion","sample_message_ids":[]}`},
		{"stale revision", all, refusal("archive_revision_changed"), nil, `{"error":"archive_revision_changed","operation_may_have_completed":false}`},
		{"multiple accounts", generated.ExploreSelection{Mode: "all_matching", CacheRevision: "rev"}, preflight(2, 2), refusal("multi_account_selection"), `{"error":"multi_account_selection","operation_may_have_completed":false}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &recordingOperations{results: []*OperationResult{tc.preflight}}
			wantCalls := []string{operationPreflightDeletionSelection}
			if tc.dry != nil {
				backend.results = append(backend.results, tc.dry)
				wantCalls = append(wantCalls, operationStageDeletionSelection)
			}
			h := &handlers{deletionSelections: backend}
			result, err := h.previewBulkAction(t.Context(), toolRequest{arguments: map[string]any{"action": ToolStageDeletion, "selection": tc.selection}})
			require.NoError(t, err)
			assert.Equal(t, tc.preflight.IsError || (tc.dry != nil && tc.dry.IsError), result.isError)
			assert.Empty(t, result.inputRequests)
			assert.JSONEq(t, tc.want, string(result.structuredContent))
			assert.JSONEq(t, tc.want, result.text)
			require.Equal(t, wantCalls, backend.names)
			assert.Equal(t, map[string]any{"selection": tc.selection}, backend.args[0])
			if tc.dry != nil {
				assert.Equal(t, map[string]any{"dry_run": true, "selection": tc.selection, "operation_token": "private-grant"}, backend.args[1])
			}
		})
	}
}

func TestPreviewBulkActionRejectsChangedEligibility(t *testing.T) {
	account := "owner@example.com"
	matched, skipped := int64(3), int64(2)
	backend := &recordingOperations{results: []*OperationResult{
		{Output: generated.ExplorePreflightResponse{Count: matched, DeletableCount: 2, OperationToken: "private-grant"}},
		{Output: generated.StageDeletionResponse{
			Account: &account, DryRun: true, MatchedCount: &matched, MessageCount: 1, SkippedCount: &skipped, SampleGmailIds: []string{"first"},
		}},
	}}
	h := &handlers{deletionSelections: backend}
	result, err := h.previewBulkAction(t.Context(), toolRequest{arguments: map[string]any{
		"action": ToolStageDeletion, "selection": generated.ExploreSelection{Mode: "all_matching", CacheRevision: "rev"},
	}})
	var internal *internalError
	require.ErrorAs(t, err, &internal)
	assert.Nil(t, result)
	require.Equal(t, []string{operationPreflightDeletionSelection, operationStageDeletionSelection}, backend.names)
	assert.Equal(t, true, backend.args[1]["dry_run"])
}

func TestPreviewBulkActionRefusals(t *testing.T) {
	schema, err := previewBulkActionDefinition().inputSchema.Resolve(nil)
	require.NoError(t, err)
	selection := map[string]any{"mode": "all_matching", "cache_revision": "rev", "predicate": map[string]any{}, "search_provenance": map[string]any{}}
	require.NoError(t, schema.Validate(map[string]any{"action": ToolStageDeletion, "selection": selection}))
	unknown := maps.Clone(selection)
	unknown["predicate"] = map[string]any{"unknown": true}
	for _, args := range []map[string]any{
		{"selection": selection},
		{"action": ToolStageDeletion},
		{"action": "delete", "selection": selection},
		{"action": ToolStageDeletion, "selection": nil},
		{"action": ToolStageDeletion, "selection": selection, "extra": true},
		{"action": ToolStageDeletion, "selection": unknown},
	} {
		assert.Error(t, schema.Validate(args), "arguments: %#v", args)
	}
}
