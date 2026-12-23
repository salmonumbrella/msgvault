package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/notionmeetings"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

type fakeNotionProbe struct {
	result      *notionmeetings.QueryResult
	block       *notionmeetings.Block
	err         error
	blockErrors map[string]error
	usersErr    error
	blockIDs    *[]string
}

func (fakeNotionProbe) RetrievePageMarkdown(_ context.Context, id string, _ bool) (*notionmeetings.MarkdownPage, error) {
	return &notionmeetings.MarkdownPage{Object: "page_markdown", ID: id, Raw: []byte(fmt.Sprintf(`{"object":"page_markdown","id":%q,"markdown":""}`, id))}, nil
}

func (f fakeNotionProbe) QueryMeetingNotes(context.Context, int) (*notionmeetings.QueryResult, error) {
	return f.result, f.err
}

func (f fakeNotionProbe) RetrieveBlock(_ context.Context, id string) (*notionmeetings.Block, error) {
	if f.blockIDs != nil {
		*f.blockIDs = append(*f.blockIDs, id)
	}
	if err := f.blockErrors[id]; err != nil {
		return nil, err
	}
	return f.block, nil
}

func (f fakeNotionProbe) RetrieveBlockChildren(context.Context, string, string) (*notionmeetings.BlockPage, error) {
	return &notionmeetings.BlockPage{}, nil
}

func (f fakeNotionProbe) ListUsers(context.Context, string) (*notionmeetings.UserPage, error) {
	return &notionmeetings.UserPage{}, f.usersErr
}

func TestResolveNotionMeetingsSourcesRequiresProbeIdentifierForMultipleSources(t *testing.T) {
	cfg := testConfigValue()

	assert := assert.New(t)
	require := require.New(t)
	previous := cfg
	t.Cleanup(func() { cfg = previous })
	cfg = &config.Config{NotionMeetings: []config.NotionMeetingsSource{
		{Identifier: "personal", Token: "secret-1"},
		{Identifier: "work", Token: "secret-2"},
	}}
	testCtx := testInvocationContext(t.Context(), cfg, invocationOptions{})
	_ = testCtx

	_, err := resolveNotionMeetingsSources(nil, true, cfg)
	require.Error(err)
	assert.Contains(err.Error(), "multiple [[notion_meetings]]")

	sources, err := resolveNotionMeetingsSources([]string{"work"}, true, cfg)
	require.NoError(err)
	require.Len(sources, 1)
	assert.Equal("work", sources[0].Identifier)
}

func TestRunNotionMeetingsProbeReadContent(t *testing.T) {
	blockUnavailable := errors.New("block endpoint unavailable")
	denied := &notionmeetings.APIError{Kind: notionmeetings.ErrUnauthorized, Status: 401}
	missing := &notionmeetings.APIError{Kind: notionmeetings.ErrProvider, Status: 404, Code: "object_not_found"}
	for _, tc := range []struct {
		name, want                              string
		sections                                *notionmeetings.MeetingChildren
		blockErr, sectionErr, notesErr, wantErr error
		wantIDs                                 []string
	}{
		{name: "available", wantIDs: []string{"meeting-1", "summary-1"}},
		{name: "missing first section", sectionErr: missing, wantIDs: []string{"meeting-1", "summary-1", "notes-1"}},
		{name: "all sections missing", sectionErr: missing, notesErr: missing, wantErr: missing, wantIDs: []string{"meeting-1", "summary-1", "notes-1"}},
		{name: "later section denied", sectionErr: missing, notesErr: denied, wantErr: denied, wantIDs: []string{"meeting-1", "summary-1", "notes-1"}},
		{name: "first section denied", sectionErr: denied, wantErr: denied, wantIDs: []string{"meeting-1", "summary-1"}},
		{name: "block unavailable", blockErr: blockUnavailable, wantErr: blockUnavailable},
		{name: "no section blocks", sections: &notionmeetings.MeetingChildren{}, want: "Read Content: not tested (no section blocks)", wantIDs: []string{"meeting-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			var ids []string
			sections := notionmeetings.MeetingChildren{SummaryBlockID: "summary-1", NotesBlockID: "notes-1"}
			if tc.sections != nil {
				sections = *tc.sections
			}
			err := runNotionMeetingsProbe(t.Context(), &out, fakeNotionProbe{
				result: &notionmeetings.QueryResult{Results: []notionmeetings.MeetingNote{{ID: "meeting-1", MeetingNotes: notionmeetings.MeetingNotesData{Title: []notionmeetings.RichText{{PlainText: "Private meeting title"}}, Children: sections}}}, HasMore: true},
				block:  &notionmeetings.Block{Type: "meeting_notes"}, blockIDs: &ids,
				blockErrors: map[string]error{"meeting-1": tc.blockErr, "summary-1": tc.sectionErr, "notes-1": tc.notesErr},
			}, nil)

			if tc.wantIDs != nil {
				assert.Equal(t, tc.wantIDs, ids)
			}
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
				want := tc.want
				if want == "" {
					want = "Read Content: available"
				}
				assert.Contains(t, out.String(), want)
				assert.Contains(t, out.String(), "Returned meetings: 1")
				assert.Contains(t, out.String(), "Partial coverage: true")
				assert.Contains(t, out.String(), "User Information: available")
				assert.NotContains(t, out.String(), "meeting-1")
				assert.NotContains(t, out.String(), "Private meeting title")
			}
		})
	}
}

func TestRunNotionMeetingsProbeDegradesWithoutUserInformation(t *testing.T) {
	var out bytes.Buffer
	err := runNotionMeetingsProbe(t.Context(), &out, fakeNotionProbe{
		result: &notionmeetings.QueryResult{}, usersErr: notionmeetings.ErrUserInformation,
	}, nil)
	require.NoError(t, err)
	assert.Contains(t, out.String(), "Read Content: not tested")
	assert.Contains(t, out.String(), "User Information: unavailable")
}

func TestRunNotionMeetingsProbeDegradesOnTransientUserListingFailure(t *testing.T) {
	var out bytes.Buffer
	err := runNotionMeetingsProbe(t.Context(), &out, fakeNotionProbe{
		result: &notionmeetings.QueryResult{}, usersErr: &notionmeetings.APIError{
			Kind: notionmeetings.ErrRateLimited, Status: 503, Code: "service_unavailable",
		},
	}, nil)
	require.NoError(t, err)
	assert.Contains(t, out.String(), "User Information: unavailable")
	assert.Contains(t, out.String(), "retry budget exhausted")
}

func TestRunNotionMeetingsProbeSurfacesSystemicUserListingFailures(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "unauthorized", err: &notionmeetings.APIError{
			Kind: notionmeetings.ErrUnauthorized, Status: 401, Code: "unauthorized",
		}},
		{name: "context canceled", err: context.Canceled},
		{name: "deadline exceeded", err: context.DeadlineExceeded},
		{name: "malformed response", err: notionmeetings.ErrMalformedResponse},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			err := runNotionMeetingsProbe(t.Context(), &out, fakeNotionProbe{
				result: &notionmeetings.QueryResult{}, usersErr: tt.err,
			}, nil)
			require.Error(t, err)
			require.ErrorIs(t, err, tt.err)
		})
	}
}

func TestRunConfiguredNotionMeetingsSyncRefusesRemovedSource(t *testing.T) {
	st := testutil.NewTestStore(t)
	err := runConfiguredNotionMeetingsSync(t.Context(), st, lifecycleTestConfig(t.TempDir()), config.NotionMeetingsSource{
		Identifier: "removed", Token: "secret-token",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "add-notion-meetings removed")
}

type fakeNotionUsersProbe struct {
	user      *notionmeetings.User
	err       error
	retrieved int
}

func (f *fakeNotionUsersProbe) RetrieveUser(ctx context.Context, id string) (*notionmeetings.User, error) {
	f.retrieved++
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("missing optional lookup deadline")
	}
	return f.user, f.err
}

func TestNotionProbeUsersToken(t *testing.T) {
	verified := notionmeetings.User{Object: "user", ID: "member", Person: notionmeetings.UserPerson{Email: "member@example.com", EmailVerified: true}}
	for _, tc := range []struct {
		name        string
		user        *notionmeetings.User
		err         error
		want        string
		noAttendees bool
	}{
		{"available", &verified, nil, "Users token: verified email available for sampled attendee", false},
		{"no emails", &notionmeetings.User{Object: "user", ID: "member"}, nil, "Users token: no verified email for sampled attendee", false},
		{"missing capability", nil, notionmeetings.ErrUserInformation, "Users token: unavailable", false},
		{"request timeout", nil, fmt.Errorf("perform Notion request: %w", context.DeadlineExceeded), "Users token: unavailable", false},
		{"no attendees", nil, nil, "Users token: untested", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			users := &fakeNotionUsersProbe{user: tc.user, err: tc.err}
			var out bytes.Buffer
			probe := fakeNotionProbe{result: &notionmeetings.QueryResult{Results: []notionmeetings.MeetingNote{{ID: "meeting-1", MeetingNotes: notionmeetings.MeetingNotesData{CalendarEvent: notionmeetings.MeetingCalendarEvent{Attendees: []string{"member"}}}}}}, block: &notionmeetings.Block{}, usersErr: notionmeetings.ErrUnauthorized}
			expectedRequests := 1
			if tc.noAttendees {
				probe.result.Results = nil
				expectedRequests = 0
			}
			err := runNotionMeetingsProbe(t.Context(), &out, probe, users)
			require.NoError(t, err)
			assert.NotContains(out.String(), "unless a users token is configured")
			assert.Contains(out.String(), tc.want)
			assert.NotContains(out.String(), "member@example.com")
			assert.Equal(expectedRequests, users.retrieved)
		})
	}
}

func TestScheduledNotionSyncUsesUsersToken(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	st := testutil.NewTestStore(t)
	_, err := st.GetOrCreateSource(notionmeetings.SourceType, "work")
	require.NoError(err)
	meetingFactory, usersFactory, rebuild := newNotionMeetingsClient, newNotionUsersClient, rebuildNotionMeetingsCacheAfterScheduledSync
	t.Cleanup(func() {
		newNotionMeetingsClient, newNotionUsersClient, rebuildNotionMeetingsCacheAfterScheduledSync = meetingFactory, usersFactory, rebuild
	})
	newNotionMeetingsClient = func(_ string, token string) notionmeetings.Source {
		assert.Equal("pat-example", token)
		return fakeNotionProbe{
			result:   &notionmeetings.QueryResult{Results: []notionmeetings.MeetingNote{{Object: "block", ID: "meeting-1", Type: "meeting_notes", CreatedTime: "2026-08-29T10:00:00Z", MeetingNotes: notionmeetings.MeetingNotesData{Status: "notes_ready", CalendarEvent: notionmeetings.MeetingCalendarEvent{Attendees: []string{"member"}}}}}},
			block:    &notionmeetings.Block{Object: "block", ID: "meeting-1", Type: "meeting_notes"},
			usersErr: notionmeetings.ErrUnauthorized,
		}
	}
	users := &fakeNotionUsersProbe{user: &notionmeetings.User{ID: "member", Person: notionmeetings.UserPerson{Email: "member@example.com", EmailVerified: true}}}
	newNotionUsersClient = func(_ string, token string) notionmeetings.UserSource {
		assert.Equal("ntn-example", token)
		return users
	}
	rebuildNotionMeetingsCacheAfterScheduledSync = func(context.Context, string) error { return nil }
	t.Setenv("EXAMPLE_MEETINGS", "pat-example")
	t.Setenv("EXAMPLE_USERS", "ntn-example")
	err = runConfiguredNotionMeetingsSync(t.Context(), st, lifecycleTestConfig(t.TempDir()), config.NotionMeetingsSource{Identifier: "work", AccountEmail: "owner@example.com", TokenEnv: "EXAMPLE_MEETINGS", UsersTokenEnv: "EXAMPLE_USERS"})
	require.NoError(err)
	assert.Equal(1, users.retrieved)
	_, absent, err := configuredNotionClients(&config.Config{}, config.NotionMeetingsSource{Token: "pat-example"})
	require.NoError(err)
	assert.Nil(absent)
}

func TestNotionSyncSummaryReportsPartialCoverage(t *testing.T) {
	var out bytes.Buffer
	writeNotionMeetingsSummary(&out, &notionmeetings.ImportSummary{PartialCoverage: true})
	assert.Contains(t, out.String(), "  Coverage: partial\n")
}

func TestNotionConnectionSecret(t *testing.T) {
	original := newNotionMeetingsClient
	t.Cleanup(func() { newNotionMeetingsClient = original })
	newNotionMeetingsClient = func(_, _ string) notionmeetings.Source {
		assert.Fail(t, "unexpected client construction")
		return nil
	}
	_, _, err := configuredNotionClients(&config.Config{}, config.NotionMeetingsSource{Token: "fixture-key", UsersTokenFile: t.TempDir()})
	require.Error(t, err)

	_, _, err = configuredNotionClients(&config.Config{}, config.NotionMeetingsSource{Identifier: "work"})
	require.ErrorContains(t, err, "config.toml")
	require.ErrorContains(t, err, "token_file")
	require.ErrorContains(t, err, "token_env")
}

func TestNotionConnectionSecretPreflight(t *testing.T) {
	markDaemonCLISubprocessForTest(t)
	cfg := lifecycleTestConfig(t.TempDir())
	cfg.NotionMeetings = []config.NotionMeetingsSource{
		{Identifier: "first", AccountEmail: "first@example.com", Token: "example"},
		{Identifier: "second", AccountEmail: "second@example.com", Token: "example", UsersTokenFile: filepath.Join(t.TempDir(), "missing")},
	}
	cmd := &cobra.Command{Use: "sync-notion-meetings"}
	cmd.SetContext(withStoreResolverConfig(t, cfg))
	var out bytes.Buffer
	cmd.SetOut(&out)
	original, refresh := newNotionMeetingsClient, rebuildNotionMeetingsCacheAfterWrite
	t.Cleanup(func() { newNotionMeetingsClient, rebuildNotionMeetingsCacheAfterWrite = original, refresh })
	newNotionMeetingsClient = func(_, _ string) notionmeetings.Source { return fakeNotionProbe{result: &notionmeetings.QueryResult{}} }
	rebuildNotionMeetingsCacheAfterWrite = func(string, *invocation) error { return nil }

	err := syncNotionMeetingsCmd.RunE(cmd, nil)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.ErrorContains(t, err, "second")
	_, err = os.Stat(cfg.DatabaseDSN())
	require.ErrorIs(t, err, os.ErrNotExist, "all selected accounts must validate before opening the archive")

	st, err := store.Open(cfg.DatabaseDSN())
	require.NoError(t, err)
	require.NoError(t, st.InitSchemaContext(t.Context()))
	_, err = st.GetOrCreateSource(notionmeetings.SourceType, "first")
	require.NoError(t, err)
	require.NoError(t, st.Close())
	require.NoError(t, syncNotionMeetingsCmd.RunE(cmd, []string{"first"}))
	assert.Contains(t, out.String(), "Notion meetings sync complete")
}
