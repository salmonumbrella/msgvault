package cmd

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/store"
)

func TestBuildCacheProviderMailboxRepair(t *testing.T) {
	for _, csv := range []string{"", "1"} {
		t.Run(map[string]string{"": "scanner", "1": "csv"}[csv], func(t *testing.T) {
			requirements := require.New(t)
			assertions := assert.New(t)

			t.Setenv("MSGVAULT_FORCE_CSV_SNAPSHOT", csv)
			root := t.TempDir()
			path := filepath.Join(root, "archive.db")
			st, err := store.Open(path)
			requirements.NoError(err)
			t.Cleanup(func() { _ = st.Close() })
			requirements.NoError(st.InitSchema())
			var unreadID int64
			for _, provider := range []string{"gmail", "imap", "msmail"} {
				src, err := st.GetOrCreateSource(provider, provider+"@example.test")
				requirements.NoError(err)
				conv, err := st.EnsureConversation(t.Context(), src.ID, "thread", "Mailbox fixture")
				requirements.NoError(err)
				id, err := st.UpsertMessage(&store.Message{SourceID: src.ID, SourceMessageID: "mail-1", ConversationID: conv, MessageType: "email", SentAt: sql.NullTime{Time: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC), Valid: true}})
				requirements.NoError(err)
				switch provider {
				case "gmail":
					var labels []int64
					for _, name := range []string{"INBOX", "UNREAD"} {
						label, err := st.EnsureLabel(t.Context(), src.ID, name, name, "system")
						requirements.NoError(err)
						labels = append(labels, label)
						if name == "UNREAD" {
							unreadID = label
						}
					}
					_, err = st.ReconcileMessageLabels(t.Context(), id, labels, true)
					requirements.NoError(err)
				case "imap":
					requirements.NoError(st.ApplyIMAPMailboxDeltas(src.ID, []store.IMAPMailboxDelta{{Mailbox: "INBOX", State: store.IMAPFolderState{Mailbox: "INBOX", UIDValidity: 1, UIDNext: 2}, Memberships: []store.IMAPMembershipObservation{{UID: 1, CanonicalSourceMessageID: "mail-1", Flags: []string{}}}}}))
				case "msmail":
					requirements.NoError(st.ObserveMicrosoftMailboxesContext(t.Context(), src.ID, []store.MicrosoftMailboxObservation{
						{ProviderID: "mail-1", Inbox: new(true), Read: new(false)},
					}))
				}
			}
			analytics := filepath.Join(root, "analytics")
			_, err = buildCache(t.Context(), path, analytics, true)
			requirements.NoError(err)
			check := func(want int64) {
				t.Helper()
				engine, err := query.NewDuckDBEngine(t.Context(), analytics, path, st.DB())
				requirements.NoError(err)
				defer func() { _ = engine.Close() }()
				page, err := engine.Explore(t.Context(), query.ExploreRequest{Context: query.Context{InboxStates: []string{"inbox"}, ReadStates: []string{"unread"}}})
				requirements.NoError(err)
				assertions.Equal(want, page.TotalCount)
				for _, row := range page.Rows {
					assertions.Equal("inbox", row.InboxState)
					assertions.Equal("unread", row.ReadState)
					assertions.NotEmpty(row.SourceIdentifier)
				}
			}
			check(3)
			var gmailID int64
			requirements.NoError(st.DB().QueryRowContext(t.Context(), "SELECT m.id FROM messages m JOIN sources s ON s.id=m.source_id WHERE s.source_type='gmail'").Scan(&gmailID))
			requirements.NoError(st.RemoveMessageLabels(t.Context(), gmailID, []int64{unreadID}))
			result, err := buildCache(t.Context(), path, analytics, false)
			requirements.NoError(err)
			assertions.True(result.IdentityOnly, "state-only changes repair child datasets")
			check(2)
			if csv == "" {
				assertProviderMailboxSavedViewMCP(t, st, path, analytics, false)
			}
			var imapSource int64
			requirements.NoError(st.DB().QueryRowContext(t.Context(), "SELECT id FROM sources WHERE source_type='imap'").Scan(&imapSource))
			delta := []store.IMAPMailboxDelta{{Mailbox: "INBOX", State: store.IMAPFolderState{Mailbox: "INBOX", UIDValidity: 1, UIDNext: 2}, Memberships: []store.IMAPMembershipObservation{{UID: 1, CanonicalSourceMessageID: "mail-1", Flags: []string{"\\Seen"}}}}}
			requirements.NoError(st.ApplyIMAPMailboxDeltas(imapSource, delta))
			result, err = buildCache(t.Context(), path, analytics, false)
			requirements.NoError(err)
			assertions.True(result.IdentityOnly)
			check(1)

			// Merged mail is archive-only, so its old account's state is unknown.
			var liveMicrosoft int64
			requirements.NoError(st.DB().QueryRowContext(t.Context(), "SELECT id FROM sources WHERE source_type='msmail'").Scan(&liveMicrosoft))
			history, err := st.GetOrCreateSource("msmail", "history@example.test")
			requirements.NoError(err)
			conv, err := st.EnsureConversation(t.Context(), history.ID, "history-thread", "Merged fixture")
			requirements.NoError(err)
			_, err = st.UpsertMessage(&store.Message{SourceID: history.ID, SourceMessageID: "history-1", ConversationID: conv, MessageType: "email", Subject: sql.NullString{String: "Merged fixture", Valid: true}, SentAt: sql.NullTime{Time: time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC), Valid: true}})
			requirements.NoError(err)
			requirements.NoError(st.ObserveMicrosoftMailboxesContext(t.Context(), history.ID, []store.MicrosoftMailboxObservation{
				{ProviderID: "history-1", Inbox: new(true), Read: new(false)},
			}))
			_, err = buildCache(t.Context(), path, analytics, false)
			requirements.NoError(err)
			check(2)
			_, err = st.MergeSourcesContext(t.Context(), store.MergeSourcesRequest{FromSourceID: history.ID, IntoSourceID: liveMicrosoft})
			requirements.NoError(err)
			_, err = buildCache(t.Context(), path, analytics, false)
			requirements.NoError(err)
			check(1)
		})
	}
}

// A Gmail sync can adopt a retained label, such as one a source merge left
// without a provider ID, without renaming it or touching its messages. An
// incremental build still refreshes the cached state that adoption changes.
func TestBuildCacheRefreshesMailboxStateAfterLabelAdoption(t *testing.T) {
	for _, tc := range []struct {
		name, providerID, labelType string
		own                         bool // the message already has an own provider label
		before, after               string
	}{
		{"Receipts", "Label_42", "user", false, "unknown", "outside"},
		{"INBOX", "INBOX", "system", true, "outside", "inbox"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requirements := require.New(t)
			assertions := assert.New(t)
			root := t.TempDir()
			path := filepath.Join(root, "archive.db")
			st, err := store.Open(path)
			requirements.NoError(err)
			t.Cleanup(func() { _ = st.Close() })
			requirements.NoError(st.InitSchema())
			src, err := st.GetOrCreateSource("gmail", "gmail@example.test")
			requirements.NoError(err)
			conv, err := st.EnsureConversation(t.Context(), src.ID, "thread", "Mailbox fixture")
			requirements.NoError(err)
			id, err := st.UpsertMessage(&store.Message{SourceID: src.ID, SourceMessageID: "mail-1", ConversationID: conv, MessageType: "email", SentAt: sql.NullTime{Time: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC), Valid: true}})
			requirements.NoError(err)
			var retained int64
			requirements.NoError(st.DB().QueryRowContext(t.Context(),
				`INSERT INTO labels (source_id, name, label_type) VALUES (?, ?, ?) RETURNING id`, src.ID, tc.name, tc.labelType).Scan(&retained))
			labels := []int64{retained}
			if tc.own {
				projects, err := st.EnsureLabel(t.Context(), src.ID, "Label_1", "Projects", "user")
				requirements.NoError(err)
				labels = append(labels, projects)
			}
			requirements.NoError(st.AddMessageLabels(t.Context(), id, labels))
			analytics := filepath.Join(root, "analytics")
			_, err = buildCache(t.Context(), path, analytics, true)
			requirements.NoError(err)
			cached := func() string {
				t.Helper()
				engine, err := query.NewDuckDBEngine(t.Context(), analytics, path, st.DB())
				requirements.NoError(err)
				defer func() { _ = engine.Close() }()
				page, err := engine.Explore(t.Context(), query.ExploreRequest{})
				requirements.NoError(err)
				requirements.Len(page.Rows, 1)
				return page.Rows[0].InboxState
			}
			requirements.Equal(tc.before, cached())

			_, err = st.EnsureLabelsBatch(t.Context(), src.ID, map[string]store.LabelInfo{tc.providerID: {Name: tc.name, Type: tc.labelType}})
			requirements.NoError(err)
			result, err := buildCache(t.Context(), path, analytics, false)
			requirements.NoError(err)
			assertions.True(result.IdentityOnly, "a label adoption repairs child datasets")
			assertions.Equal(tc.after, cached())
		})
	}
}

// An incremental build that appends new messages also replaces the cached
// state of an older message whose provider state changed in the same window.
func TestBuildCacheReplacesMailboxStateWithNewMessages(t *testing.T) {
	for _, csv := range []string{"", "1"} {
		t.Run(map[string]string{"": "scanner", "1": "csv"}[csv], func(t *testing.T) {
			requirements := require.New(t)
			assertions := assert.New(t)
			t.Setenv("MSGVAULT_FORCE_CSV_SNAPSHOT", csv)
			root := t.TempDir()
			path := filepath.Join(root, "archive.db")
			st, err := store.Open(path)
			requirements.NoError(err)
			t.Cleanup(func() { _ = st.Close() })
			requirements.NoError(st.InitSchema())
			src, err := st.GetOrCreateSource("gmail", "gmail@example.test")
			requirements.NoError(err)
			conv, err := st.EnsureConversation(t.Context(), src.ID, "thread", "Mailbox fixture")
			requirements.NoError(err)
			var labels []int64
			for _, name := range []string{"INBOX", "UNREAD"} {
				label, err := st.EnsureLabel(t.Context(), src.ID, name, name, "system")
				requirements.NoError(err)
				labels = append(labels, label)
			}
			unread := labels[1]
			addUnread := func(sourceMessageID string, day int) int64 {
				id, err := st.UpsertMessage(&store.Message{SourceID: src.ID, SourceMessageID: sourceMessageID, ConversationID: conv, MessageType: "email", SentAt: sql.NullTime{Time: time.Date(2026, 1, day, 12, 0, 0, 0, time.UTC), Valid: true}})
				requirements.NoError(err)
				_, err = st.ReconcileMessageLabels(t.Context(), id, labels, true)
				requirements.NoError(err)
				return id
			}
			inboxUnread := func() []int64 {
				t.Helper()
				engine, err := query.NewDuckDBEngine(t.Context(), filepath.Join(root, "analytics"), path, st.DB())
				requirements.NoError(err)
				defer func() { _ = engine.Close() }()
				page, err := engine.Explore(t.Context(), query.ExploreRequest{Context: query.Context{InboxStates: []string{"inbox"}, ReadStates: []string{"unread"}}})
				requirements.NoError(err)
				var ids []int64
				for _, row := range page.Rows {
					requirements.NotNil(row.AnchorMessageID)
					ids = append(ids, *row.AnchorMessageID)
				}
				return ids
			}
			analytics := filepath.Join(root, "analytics")
			first := addUnread("mail-1", 1)
			_, err = buildCache(t.Context(), path, analytics, true)
			requirements.NoError(err)
			assertions.ElementsMatch([]int64{first}, inboxUnread())

			second := addUnread("mail-2", 2)
			_, err = buildCache(t.Context(), path, analytics, false)
			requirements.NoError(err)
			assertions.ElementsMatch([]int64{first, second}, inboxUnread(), "appending keeps older state")

			requirements.NoError(st.RemoveMessageLabels(t.Context(), first, []int64{unread}))
			third := addUnread("mail-3", 3)
			_, err = buildCache(t.Context(), path, analytics, false)
			requirements.NoError(err)
			assertions.ElementsMatch([]int64{second, third}, inboxUnread(), "a journaled change replaces older state")
		})
	}
}

func TestBuildCacheConversationState(t *testing.T) {
	for _, csv := range []string{"", "1"} {
		t.Run(map[string]string{"": "scanner", "1": "csv"}[csv], func(t *testing.T) {
			t.Setenv("MSGVAULT_FORCE_CSV_SNAPSHOT", csv)
			ctx := t.Context()
			root := t.TempDir()
			path, analytics := filepath.Join(root, "archive.db"), filepath.Join(root, "analytics")
			st, err := store.Open(path)
			require.NoError(t, err)
			t.Cleanup(func() { _ = st.Close() })
			require.NoError(t, st.InitSchemaContext(ctx))
			src, err := st.GetOrCreateSource("beeper", "synthetic")
			require.NoError(t, err)
			alice, err := st.EnsureParticipant("alice@example.test", "Alice", "example.test")
			require.NoError(t, err)
			at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
			var target, anchor int64
			bob, err := st.EnsureParticipant("bob@example.test", "Bob", "example.test")
			require.NoError(t, err)
			for n, name := range []string{"quiet", "newer"} {
				sender, display := alice, "Alice"
				if name == "newer" {
					sender, display = bob, "Bob"
				}
				conv, err := st.EnsureConversationWithType(src.ID, name, "direct_chat", name)
				require.NoError(t, err)
				for j, suffix := range []string{"a", "b"} {
					id, err := st.UpsertMessage(&store.Message{SourceID: src.ID, ConversationID: conv, SourceMessageID: name + suffix, MessageType: "beeper", SenderID: sql.NullInt64{Int64: sender, Valid: true}, SentAt: sql.NullTime{Time: at.Add(time.Duration(n*2+j) * time.Hour), Valid: true}})
					require.NoError(t, err)
					require.NoError(t, st.ReplaceMessageRecipients(id, "from", []int64{sender}, []string{display}))
					if n == 0 {
						target, anchor = conv, id
					}
				}
			}
			_, err = buildCache(ctx, path, analytics, true)
			require.NoError(t, err)
			live := query.NewLiveExploreEngine(st.DB(), path)
			t.Cleanup(func() { _ = live.Close() })
			first, revision, err := live.ListConversationsSnapshot(ctx, query.TextFilter{})
			require.NoError(t, err)
			require.Len(t, first, 2)
			assert.Equal(t, "unknown", first[0].ReadState)
			assert.Nil(t, first[0].UnreadCount)
			checkDataset := func(inbox, read string, observed bool) {
				t.Helper()
				db, err := sql.Open("duckdb", "")
				require.NoError(t, err)
				defer func() { _ = db.Close() }()
				var gotInbox, gotRead string
				var unread, mentions sql.NullInt64
				var muted, lowPriority, pinned sql.NullBool
				err = db.QueryRowContext(ctx, `SELECT inbox_state, read_state, unread_count, unread_mentions_count, is_muted, is_low_priority, is_pinned FROM read_parquet(?) WHERE id = ?`, filepath.Join(analytics, "conversations", "*.parquet"), target).Scan(&gotInbox, &gotRead, &unread, &mentions, &muted, &lowPriority, &pinned)
				require.NoError(t, err)
				assert.Equal(t, inbox, gotInbox)
				assert.Equal(t, read, gotRead)
				assert.Equal(t, sql.NullInt64{Int64: 0, Valid: observed}, unread)
				wantMentions := sql.NullInt64{}
				if observed {
					wantMentions = sql.NullInt64{Int64: 2, Valid: true}
				}
				assert.Equal(t, wantMentions, mentions)
				assert.Equal(t, sql.NullBool{Bool: false, Valid: observed}, muted)
				assert.Equal(t, sql.NullBool{Bool: observed, Valid: observed}, lowPriority)
				assert.Equal(t, sql.NullBool{}, pinned)
			}
			checkDataset("unknown", "unknown", false)
			observe := func(archived bool, when time.Time) {
				t.Helper()
				err := st.ObserveProviderConversationsContext(ctx, src.ID, when, []store.ProviderConversationObservation{{SourceConversationID: "quiet", IsArchived: &archived, UnreadCount: new(int64(0)), MarkedUnread: new(true), IsLowPriority: new(true), IsMuted: new(false), UnreadMentionsCount: new(int64(2))}}, nil)
				require.NoError(t, err)
				result, err := buildCache(ctx, path, analytics, false)
				require.NoError(t, err)
				assert.True(t, result.IdentityOnly)
			}
			check := func(inbox string) {
				t.Helper()
				engine, err := query.NewDuckDBEngine(ctx, analytics, path, st.DB())
				require.NoError(t, err)
				defer func() { _ = engine.Close() }()
				req := query.ExploreRequest{Context: query.Context{InboxStates: []string{inbox}, ReadStates: []string{"unread"}}}
				for _, explore := range []func(context.Context, query.ExploreRequest) (*query.ExploreResponse, error){engine.Explore, live.Explore} {
					page, err := explore(ctx, req)
					require.NoError(t, err)
					require.Len(t, page.Rows, 1)
					row := page.Rows[0]
					assert.Equal(t, &target, row.ConversationID)
					assert.Equal(t, &anchor, row.AnchorMessageID)
					assert.Equal(t, int64(2), row.MessageCount)
					assert.Equal(t, inbox, row.InboxState)
					assert.Equal(t, "unread", row.ReadState)
				}
				people, err := engine.SearchPeople(ctx, query.PersonSearchRequest{Explore: req})
				require.NoError(t, err)
				require.Len(t, people.Rows, 1)
				assert.Equal(t, alice, people.Rows[0].ID)
				// Person activity counts the chat as one logical entry, while
				// Explore reports both messages in that conversation.
				assert.Equal(t, int64(1), people.Rows[0].ActivityCount)
				unfiltered, err := engine.SearchPeople(ctx, query.PersonSearchRequest{Explore: query.ExploreRequest{Context: query.Context{ParticipantIDs: []int64{alice}}}})
				require.NoError(t, err)
				require.Len(t, unfiltered.Rows, 1)
				assert.Equal(t, people.Rows[0].ActivityCount, unfiltered.Rows[0].ActivityCount)
				wrong := "outside"
				if inbox == "outside" {
					wrong = "inbox"
				}
				people, err = engine.SearchPeople(ctx, query.PersonSearchRequest{Explore: query.ExploreRequest{Context: query.Context{ParticipantIDs: []int64{alice}, InboxStates: []string{wrong}, ReadStates: []string{"unread"}}}})
				require.NoError(t, err)
				assert.Empty(t, people.Rows)
				filter := query.TextFilter{InboxState: inbox, ReadState: "unread", SourceType: "beeper", Pagination: query.Pagination{Limit: 1}}
				for _, list := range []func(context.Context, query.TextFilter) ([]query.ConversationRow, error){engine.ListConversations, live.ListConversations} {
					rows, err := list(ctx, filter)
					require.NoError(t, err)
					require.Len(t, rows, 1)
					row := rows[0]
					assert.Equal(t, target, row.ConversationID)
					assert.Equal(t, inbox, row.InboxState)
					assert.Equal(t, "unread", row.ReadState)
					assert.Equal(t, new(int64(0)), row.UnreadCount)
					assert.Equal(t, new(int64(2)), row.UnreadMentionsCount)
					assert.Equal(t, new(false), row.IsMuted)
					assert.Equal(t, new(true), row.IsLowPriority)
					assert.Nil(t, row.IsPinned)
				}
				_, next, err := live.ListConversationsSnapshot(ctx, query.TextFilter{})
				require.NoError(t, err)
				assert.NotEqual(t, revision, next)
				revision = next
				checkDataset(inbox, "unread", true)
			}
			observe(false, at)
			check("inbox")
			if csv == "" {
				assertProviderMailboxSavedViewMCP(t, st, path, analytics, true)
			}
			_, err = st.DB().ExecContext(ctx, "UPDATE conversations SET conversation_type='group_chat' WHERE id=?", target)
			require.NoError(t, err)
			result, err := buildCacheDerivedOnly(ctx, path, analytics)
			require.NoError(t, err)
			assert.True(t, result.IdentityOnly)
			checkDataset("inbox", "unread", true)
			observe(true, at.Add(time.Hour))
			check("outside")
		})
	}
}
