package slack

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/jobctx"
)

func rescanFixture(t *testing.T, messages ...fakeMsg) (*fakeSlack, *Importer, ImportOptions) {
	t.Helper()
	f := testWorkspace(t)
	f.convs = f.convs[:1]
	f.convs[0].Msgs = messages
	imp, opts := testImporter(t, f)
	imp.now = func() time.Time { return tsBase.Add(25*time.Hour + 123456*time.Microsecond) }
	return f, imp, opts
}

func assertSlackDeleted(t *testing.T, imp *Importer, id string, want bool) {
	t.Helper()
	ids, err := imp.store.MessageExistsBatchContext(t.Context(), imp.sourceID, []string{id})
	require.NoError(t, err)
	require.Contains(t, ids, id)
	deleted, err := imp.store.MessageDeletedFromSourceContext(t.Context(), imp.sourceID, id)
	require.NoError(t, err)
	assert.Equal(t, want, deleted, id)
}

func rescanBody(t *testing.T, imp *Importer, sourceID int64, id string) string {
	t.Helper()
	ids, err := imp.store.MessageExistsBatchContext(t.Context(), sourceID, []string{id})
	require.NoError(t, err)
	require.Contains(t, ids, id)
	body, err := imp.store.GetMessageBodyText(t.Context(), ids[id])
	require.NoError(t, err)
	return body
}

func TestRescanPinnedBoundaries(t *testing.T) {
	t.Parallel()
	for _, replies := range []bool{false, true} {
		t.Run(fmt.Sprintf("replies=%t", replies), func(t *testing.T) {
			f, imp, opts := rescanFixture(t)
			opts.EditRescanWindow = 48 * time.Hour
			lower := imp.now().Add(-opts.EditRescanWindow)
			upper := imp.now().Add(-time.Hour)
			edges := []time.Time{lower.Add(-time.Microsecond), lower, upper, upper.Add(time.Microsecond)}
			var msgs []fakeMsg
			for _, edge := range edges {
				msgs = append(msgs, fakeMsg{TS: tsFormat(edge), Text: "retained", User: "UME"})
			}
			c := f.convs[0]
			root := ts(-57600)
			if replies {
				for i := range msgs {
					msgs[i].ThreadTS = root
				}
				c.Msgs = []fakeMsg{{TS: root, Text: "old parent", User: "UME", Replies: msgs}}
			} else {
				c.Msgs = msgs
			}
			sum, err := imp.Import(t.Context(), opts)
			require.NoError(t, err)
			// Model a saved coverage pin behind an already archived arrival.
			state := requireResumeState(t, imp, sum.SourceID)
			state.EnsureConv(c.ID).Cursor = tsFormat(upper)
			run, err := imp.store.StartSync(sum.SourceID, "slack")
			require.NoError(t, err)
			require.NoError(t, imp.store.CompleteSync(run, mustMarshal(t, state)))
			// Force both sides of each boundary to share a rounded sent_at.
			for _, edge := range edges {
				_, err = imp.store.DB().ExecContext(t.Context(), imp.store.Rebind(
					"UPDATE messages SET sent_at = ? WHERE source_message_id = ?"),
					edge.Truncate(time.Second), sourceMessageID(c.ID, tsFormat(edge)))
				require.NoError(t, err)
			}
			if replies {
				c.Msgs[0].Text = "edited outside the window"
				c.Msgs[0].Replies = nil
			} else {
				c.Msgs = nil
			}
			var methods []string
			f.messagePage = func(_ http.ResponseWriter, r *http.Request) bool {
				if r.FormValue("oldest") == tsFormat(lower) {
					methods = append(methods, r.URL.Path)
					assert.Equal(t, tsFormat(upper), r.FormValue("latest"))
					assert.Equal(t, "true", r.FormValue("inclusive"))
				}
				return false
			}
			_, err = imp.Import(t.Context(), opts)
			require.NoError(t, err)
			f.messagePage = nil
			want := []string{"/conversations.history"}
			if replies {
				want = append(want, "/conversations.replies")
				assertSlackDeleted(t, imp, sourceMessageID(c.ID, root), false)
				assert.Equal(t, "old parent", rescanBody(t, imp, sum.SourceID, sourceMessageID(c.ID, root)))
			}
			assert.Equal(t, want, methods)
			for i, m := range msgs {
				assertSlackDeleted(t, imp, sourceMessageID(c.ID, m.TS), i == 1 || i == 2)
			}
			smid := sourceMessageID(c.ID, msgs[1].TS)
			assert.Equal(t, "retained", rescanBody(t, imp, sum.SourceID, smid))

			if replies {
				c.Msgs[0].Replies = msgs
			} else {
				c.Msgs = msgs
			}
			_, err = imp.Import(t.Context(), opts)
			require.NoError(t, err)
			assertSlackDeleted(t, imp, smid, false)
		})
	}
}

func TestImportRejectsNegativeLimit(t *testing.T) {
	t.Parallel()
	_, imp, opts := rescanFixture(t)
	opts.Limit = -1
	_, err := imp.Import(t.Context(), opts)
	require.ErrorContains(t, err, "limit must be non-negative")
	assert.Zero(t, imp.sourceID)
}

func TestMaintenanceRescansCompletedBackfill(t *testing.T) {
	t.Parallel()
	f, imp, opts := rescanFixture(t, fakeMsg{TS: ts(-57600), User: "UME", Text: "original"},
		fakeMsg{TS: ts(0), User: "UME", Text: "removed after walk"})
	opts.Maintenance = true
	opts.EditRescanWindow = 45 * 24 * time.Hour
	// Simulate an edit after the walk, before the explicit repair.
	opts.Progress = func(string) {
		f.mu.Lock()
		f.convs[0].Msgs[0].Text = "edited"
		f.convs[0].Msgs = f.convs[0].Msgs[:1]
		f.mu.Unlock()
	}
	sum, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assert.Equal(t, "edited", rescanBody(t, imp, sum.SourceID, "C01:"+ts(-57600)),
		"maintenance keeps a configured window wider than 30 days")
	assertSlackDeleted(t, imp, "C01:"+ts(0), true)
}

func TestRescanUsesPinnedListingAfterOverlap(t *testing.T) {
	t.Parallel()
	f, imp, opts := rescanFixture(t, fakeMsg{TS: ts(1499), User: "UME", Text: "in overlap"})
	_, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	opts.Progress = func(string) {
		f.mu.Lock()
		f.convs[0].Msgs = nil
		f.mu.Unlock()
	}
	sum, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assert.Equal(t, 1, sum.MessagesProcessed)
	assertSlackDeleted(t, imp, "C01:"+ts(1499), true)
}

func TestRescanRechecksMissingAfterOffsetShift(t *testing.T) {
	t.Parallel()
	for _, replies := range []bool{false, true} {
		t.Run(fmt.Sprintf("replies=%t", replies), func(t *testing.T) {
			f, imp, opts := rescanFixture(t)
			c := f.convs[0]
			messages := &c.Msgs
			root, skipped := "", 3
			if replies {
				// An old parent is returned first and its count includes
				// replies outside the window.
				root, skipped = ts(-57600), 4
				c.Msgs = []fakeMsg{{TS: root, User: "UME", Text: "parent"}}
				messages = &c.Msgs[0].Replies
			}
			for i := range 7 {
				*messages = append(*messages, fakeMsg{TS: ts(i), ThreadTS: root, User: "UME", Text: "original"})
			}
			sum, err := imp.Import(t.Context(), opts)
			require.NoError(t, err)
			*messages = (*messages)[2:]
			var checks []string
			f.messagePage = func(w http.ResponseWriter, r *http.Request) bool {
				oldest := r.FormValue("oldest")
				if r.FormValue("ts") != root {
					return false
				}
				if oldest == tsFormat(imp.now().Add(-config.DefaultSlackEditRescanWindow)) && r.FormValue("cursor") != "" {
					// Remove a row from page one. The next offset now
					// skips the live message at the page boundary.
					if replies {
						*messages = (*messages)[1:]
					} else {
						*messages = (*messages)[:len(*messages)-1]
					}
					for i := range *messages {
						if (*messages)[i].TS == ts(skipped) {
							(*messages)[i].Text = "edited"
						}
					}
				}
				if oldest != "" && oldest == r.FormValue("latest") {
					checks = append(checks, oldest)
					assert.Empty(t, r.FormValue("cursor"))
					assert.Equal(t, "true", r.FormValue("inclusive"))
					if oldest == ts(1) {
						page := []any{}
						if replies {
							page = append(page, c.Msgs[0].toJSON())
						}
						f.reply(w, map[string]any{"messages": page, "is_limited": true})
						return true
					}
				}
				return false
			}
			_, err = imp.Import(t.Context(), opts)
			require.NoError(t, err)
			assert.ElementsMatch(t, []string{ts(0), ts(1), ts(skipped)}, checks)
			assertSlackDeleted(t, imp, "C01:"+ts(0), true)
			assertSlackDeleted(t, imp, "C01:"+ts(1), false)
			assertSlackDeleted(t, imp, "C01:"+ts(skipped), false)
			assert.Equal(t, "edited", rescanBody(t, imp, sum.SourceID, "C01:"+ts(skipped)))
		})
	}
}

func TestRescanSkipsUnchangedMessages(t *testing.T) {
	t.Parallel()
	f := testWorkspace(t)
	f.convs = f.convs[:1]
	imp, opts := testImporter(t, f)
	imp.now = func() time.Time { return tsBase.Add(25 * time.Hour) }
	first, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	var checks, threads int
	f.messagePage = func(_ http.ResponseWriter, r *http.Request) bool {
		if r.FormValue("oldest") == r.FormValue("latest") {
			checks++
		}
		if r.FormValue("ts") != "" && r.FormValue("oldest") == tsFormat(imp.now().Add(-config.DefaultSlackEditRescanWindow)) {
			threads++
		}
		return false
	}
	sum, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assert.Zero(t, sum.MessagesUpdated)
	assert.Zero(t, checks)
	assert.Equal(t, 1, threads, "unchanged roots still discover replies")
	var count int
	require.NoError(t, imp.store.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM messages").Scan(&count))
	assert.Equal(t, first.MessagesAdded, count)
}

func TestRescanRepairsEditsAfterRestrictedAudit(t *testing.T) {
	t.Parallel()
	f, imp, opts := rescanFixture(t, fakeMsg{TS: ts(0), Text: "original", User: "UME"})
	f.scopes = "channels:read,channels:history,users:read"
	sum, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	f.convs[0].Msgs[0].Text = "edited"
	audits := 0
	f.messagePage = func(w http.ResponseWriter, r *http.Request) bool {
		if r.FormValue("oldest") != "" {
			return false
		}
		audits++
		f.reply(w, map[string]any{"messages": []any{}, "is_limited": true})
		return true
	}
	_, err = imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assert.Equal(t, 1, audits)
	assert.Equal(t, "edited", rescanBody(t, imp, sum.SourceID, "C01:"+ts(0)))
}

func TestRescanCappedHistoryRepairsOnlyInWindow(t *testing.T) {
	t.Parallel()
	for _, maintenance := range []bool{false, true} {
		t.Run(fmt.Sprintf("maintenance=%t", maintenance), func(t *testing.T) {
			root := ts(-57600)
			f, imp, opts := rescanFixture(t, fakeMsg{
				TS: root, User: "UME", Text: "old parent",
				Reactions: []map[string]any{{"name": "wave", "users": []string{"UME"}, "count": 1}},
				Replies: []fakeMsg{
					{TS: ts(0), ThreadTS: root, User: "UME", Text: "original"},
					{TS: ts(1), ThreadTS: root, User: "UME", Text: "missing reply"},
				},
			}, fakeMsg{TS: ts(2), User: "UME", Text: "missing message"})
			c := f.convs[0]
			for i := range maxRescanPages*f.pageSize + 1 {
				c.Msgs = append(c.Msgs, fakeMsg{TS: ts(3 + i), User: "UME", Text: "history"})
			}
			sum, err := imp.Import(t.Context(), opts)
			require.NoError(t, err)
			c.Msgs = append(c.Msgs[:1], c.Msgs[2:]...)
			c.Msgs[0].Text, c.Msgs[0].Reactions = "changed parent", nil
			c.Msgs[0].Replies = c.Msgs[0].Replies[:1]
			c.Msgs[0].Replies[0].Text = "edited"
			opts.Maintenance = maintenance
			_, err = imp.Import(t.Context(), opts)
			require.NoError(t, err)
			assert.Equal(t, "edited", rescanBody(t, imp, sum.SourceID, "C01:"+ts(0)))
			assert.Equal(t, "old parent", rescanBody(t, imp, sum.SourceID, "C01:"+root))
			ids, err := imp.store.MessageExistsBatchContext(t.Context(), sum.SourceID, []string{"C01:" + root})
			require.NoError(t, err)
			var reactions int
			require.NoError(t, imp.store.DB().QueryRowContext(t.Context(), imp.store.Rebind(
				"SELECT COUNT(*) FROM reactions WHERE message_id = ?"), ids["C01:"+root]).Scan(&reactions))
			assert.Equal(t, 1, reactions)
			assertSlackDeleted(t, imp, "C01:"+ts(1), false)
			assertSlackDeleted(t, imp, "C01:"+ts(2), false)

			// The same out-of-window parent now carries explicit deletion
			// evidence, even though capped history can't prove absence.
			c.tombstone(root)
			_, err = imp.Import(t.Context(), opts)
			require.NoError(t, err)
			assertSlackDeleted(t, imp, "C01:"+root, true)
			assert.Equal(t, "old parent", rescanBody(t, imp, sum.SourceID, "C01:"+root))
			assertSlackDeleted(t, imp, "C01:"+ts(1), false)
		})
	}
}

func TestRescanIncompleteHistory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		body    string
		skipped bool
	}{
		{"missing", `{"ok":true}`, false},
		{"null", `{"ok":true,"messages":null}`, false},
		{"limited", `{"ok":true,"messages":[],"is_limited":true}`, true},
		{"malformed", `{"ok":true,"messages":[{"type":"message","ts":"123.bad"}]}`, false},
		{"wrong channel", fmt.Sprintf(`{"ok":true,"messages":[{"type":"message","ts":%q,"channel":"C02"}]}`, ts(1)), false},
		{"missing cursor", `{"ok":true,"messages":[],"has_more":true}`, false},
		{"contradictory envelope", `{"ok":true,"error":"internal_error","messages":[]}`, false},
		{"gone", `{"ok":false,"error":"channel_not_found"}`, true},
		{"refused", `{"ok":false,"error":"not_in_channel"}`, false},
		{"failed continuation", `{"ok":false,"error":"internal_error"}`, false},
		{"cursor cycle", "", false},
		{"page cap", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, imp, opts := rescanFixture(t, fakeMsg{TS: ts(0), Text: "keep", User: "UME"})
			_, err := imp.Import(t.Context(), opts)
			require.NoError(t, err)
			f.convs[0].Msgs = nil
			calls := 0
			f.messagePage = func(w http.ResponseWriter, r *http.Request) bool {
				if r.FormValue("oldest") != tsFormat(imp.now().Add(-config.DefaultSlackEditRescanWindow)) {
					return false
				}
				calls++
				if tc.body == "" || (tc.name == "failed continuation" && calls == 1) {
					next := strconv.Itoa(calls)
					if tc.name == "cursor cycle" && calls == 3 {
						next = "1"
					}
					f.reply(w, map[string]any{"messages": []any{}, "response_metadata": map[string]any{"next_cursor": next}})
				} else {
					_, err := fmt.Fprint(w, tc.body)
					assert.NoError(t, err)
				}
				return true
			}
			sum, err := imp.Import(t.Context(), opts)
			if tc.skipped {
				require.NoError(t, err)
				var count int
				require.NoError(t, imp.store.DB().QueryRowContext(t.Context(),
					"SELECT COUNT(*) FROM sync_run_items WHERE status = 'skipped' AND phase = 'maintenance'").Scan(&count))
				assert.Equal(t, 1, count)
			} else {
				require.ErrorContains(t, err, "partial Slack sync")
				assert.Equal(t, 1, sum.FetchErrors)
			}
			if tc.name == "cursor cycle" {
				assert.Equal(t, 3, calls)
			}
			if tc.name == "page cap" {
				assert.Equal(t, maxRescanPages, calls)
			}
			assertSlackDeleted(t, imp, "C01:"+ts(0), false)
		})
	}
}

func TestRescanThreadCoverageIsIndependent(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"failure", "gone", "limited", "missing parent", "wrong thread", "short thread", "missing latest", "missing continuation", "no threads"} {
		t.Run(mode, func(t *testing.T) {
			parent := func(i int) fakeMsg {
				return fakeMsg{TS: ts(i), Text: "root", User: "UME", Replies: []fakeMsg{
					{TS: ts(i + 100), ThreadTS: ts(i), User: "UME", Text: "reply"},
				}}
			}
			f, imp, opts := rescanFixture(t, parent(0), parent(1), fakeMsg{TS: ts(2), Text: "missing", User: "UME"})
			_, err := imp.Import(t.Context(), opts)
			require.NoError(t, err)
			c := f.convs[0]
			c.Msgs = c.Msgs[:2]
			c.Msgs[0].Replies, c.Msgs[1].Replies = nil, nil
			opts.NoThreads = mode == "no threads"
			f.messagePage = func(w http.ResponseWriter, r *http.Request) bool {
				if r.FormValue("ts") != ts(0) {
					return false
				}
				p := c.Msgs[0].toJSON()
				switch mode {
				case "failure":
					f.replyErr(w, "internal_error")
				case "gone":
					f.replyErr(w, "thread_not_found")
				case "limited":
					f.reply(w, map[string]any{"messages": []any{p}, "is_limited": true})
				case "missing parent":
					f.reply(w, map[string]any{"messages": []any{}})
				case "wrong thread":
					f.reply(w, map[string]any{"messages": []any{p, parent(1).Replies[0].toJSON()}})
				case "short thread":
					p["reply_count"] = 1
					f.reply(w, map[string]any{"messages": []any{p}})
				case "missing latest":
					p["latest_reply"] = ts(100)
					f.reply(w, map[string]any{"messages": []any{p}})
				case "missing continuation":
					if r.FormValue("cursor") == "" {
						f.reply(w, map[string]any{"messages": []any{p}, "response_metadata": map[string]any{"next_cursor": "more"}})
					} else {
						f.reply(w, map[string]any{})
					}
				default:
					assert.Fail(t, "unexpected thread fetch")
				}
				return true
			}
			_, err = imp.Import(t.Context(), opts)
			switch mode {
			case "short thread", "missing latest":
				require.NoError(t, err)
				var skipped int
				require.NoError(t, imp.store.DB().QueryRowContext(t.Context(),
					"SELECT COUNT(*) FROM sync_run_items WHERE status = 'skipped' AND error_kind = 'slack_thread_count_mismatch'").Scan(&skipped))
				assert.Equal(t, 1, skipped)
			case "gone", "limited", "no threads":
				require.NoError(t, err)
			default:
				require.ErrorContains(t, err, "partial Slack sync")
			}
			assertSlackDeleted(t, imp, "C01:"+ts(100), false)
			assertSlackDeleted(t, imp, "C01:"+ts(101), !opts.NoThreads)
			assertSlackDeleted(t, imp, "C01:"+ts(2), true)
		})
	}
}

func TestRescanKeepsEditsButDoesNotInferAbsenceOnInterruptedListing(t *testing.T) {
	t.Parallel()
	f, imp, opts := rescanFixture(t,
		fakeMsg{TS: ts(0), User: "UME", Text: "missing"},
		fakeMsg{TS: ts(1), User: "UME", Text: "original"})
	sum, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	f.messagePage = func(w http.ResponseWriter, r *http.Request) bool {
		if r.FormValue("oldest") != tsFormat(imp.now().Add(-config.DefaultSlackEditRescanWindow)) {
			return false
		}
		assert.Equal(t, tsFormat(imp.now()), r.FormValue("latest"))
		if r.FormValue("cursor") == "" {
			edit := fakeMsg{TS: ts(1), User: "UME", Text: "edited", Edited: true}
			f.reply(w, map[string]any{"messages": []any{edit.toJSON()}, "response_metadata": map[string]any{"next_cursor": "more"}})
		} else {
			cancel(jobctx.ErrYieldedToWaiter)
		}
		return true
	}
	_, err = imp.Import(ctx, opts)
	require.ErrorIs(t, err, context.Canceled)
	assertSlackDeleted(t, imp, "C01:"+ts(0), false)
	assert.Equal(t, "edited", rescanBody(t, imp, sum.SourceID, "C01:"+ts(1)))
}

func TestRescanStagesDeletionsUntilNewThreadsFinish(t *testing.T) {
	t.Parallel()
	f, imp, opts := rescanFixture(t,
		fakeMsg{TS: ts(0), User: "UME", Text: "missing"},
		fakeMsg{TS: ts(1), User: "UME", Text: "new thread"})
	_, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	// Only the rescan sees this new thread. Its first reply request
	// comes after the last archive candidate page has been compared.
	opts.Progress = func(string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		c := f.convs[0]
		c.Msgs = c.Msgs[1:]
		c.Msgs[0].Replies = []fakeMsg{{TS: ts(2), ThreadTS: ts(1), User: "UME", Text: "reply"}}
	}
	f.onReplies = func(_, _ string) { cancel(jobctx.ErrYieldedToWaiter) }
	_, err = imp.Import(ctx, opts)
	require.ErrorIs(t, err, context.Canceled)
	assertSlackDeleted(t, imp, "C01:"+ts(0), false)
	f.mu.Lock()
	f.onReplies = nil
	f.mu.Unlock()
	opts.Progress = nil
	_, err = imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assertSlackDeleted(t, imp, "C01:"+ts(0), true)
}

func TestRescanRotatesAfterYield(t *testing.T) {
	t.Parallel()
	f := testWorkspace(t)
	f.convs = f.convs[:2]
	imp, opts := testImporter(t, f)
	now := tsBase.Add(25 * time.Hour)
	imp.now = func() time.Time { return now }
	_, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	now = now.Add(time.Hour)
	f.convs[1].Msgs = append(f.convs[1].Msgs, fakeMsg{TS: ts(1510), User: "UME", Text: "new"})
	// Rotate if the first room stalls. With enough budget to finish a
	// room, give the interrupted room the next run's first turn.
	for _, stopAt := range []int{1, 2} {
		ctx, cancel := context.WithCancelCause(t.Context())
		var visits []string
		f.mu.Lock()
		f.onHistoryReq = func(channel, cursor, oldest string) {
			if cursor == "" && oldest == tsFormat(now.Add(-config.DefaultSlackEditRescanWindow)) {
				visits = append(visits, channel)
				if len(visits) == stopAt {
					cancel(jobctx.ErrYieldedToWaiter)
				}
			}
		}
		f.mu.Unlock()
		sum, err := imp.Import(ctx, opts)
		cancel(nil)
		require.ErrorIs(t, err, context.Canceled)
		if stopAt == 1 {
			assert.Equal(t, 1, sum.MessagesAdded, "ordinary work in the second channel finished before repair")
		}
		now = now.Add(time.Minute)
		_, err = imp.Import(t.Context(), opts)
		require.NoError(t, err)
		require.Len(t, visits, stopAt+2)
		assert.NotEqual(t, visits[0], visits[stopAt], "the same room must not take every first turn")
		now = now.Add(time.Minute)
	}
}

func TestRescanProtectsBroadcastAndUncertainOwnership(t *testing.T) {
	t.Parallel()
	broadcast := fakeMsg{TS: ts(5), ThreadTS: ts(0), User: "UME", Text: "also in channel", Subtype: "thread_broadcast"}
	root := fakeMsg{TS: ts(0), User: "UME", Text: "parent", Replies: []fakeMsg{
		{TS: ts(3), ThreadTS: ts(0), User: "UME", Text: "orphan"},
		{TS: ts(4), ThreadTS: ts(0), User: "UME", Text: "wrong link"},
		broadcast,
	}}
	f, imp, opts := rescanFixture(t, root, fakeMsg{TS: ts(1), User: "UME", Text: "another root"},
		fakeMsg{TS: ts(2), User: "UME", Text: "missing raw"})
	sum, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	st := imp.store
	_, err = st.DB().ExecContext(t.Context(), st.Rebind("UPDATE messages SET reply_to_message_id = NULL WHERE source_message_id = ?"), "C01:"+ts(3))
	require.NoError(t, err)
	require.NoError(t, st.SetReplyToContext(t.Context(), sum.SourceID, "C01:"+ts(4), "C01:"+ts(1)))
	_, err = st.DB().ExecContext(t.Context(), st.Rebind("DELETE FROM message_raw WHERE message_id = (SELECT id FROM messages WHERE source_message_id = ?)"), "C01:"+ts(2))
	require.NoError(t, err)
	c := f.convs[0]
	c.Msgs[0].Replies = nil
	c.Msgs = append(c.Msgs[:2], broadcast)
	_, err = imp.Import(t.Context(), opts)
	require.NoError(t, err)
	for i := range 6 {
		assertSlackDeleted(t, imp, "C01:"+ts(i), false)
	}
	// The same broadcast is also protected when only replies returns it.
	c.Msgs = c.Msgs[:2]
	c.Msgs[0].Replies = []fakeMsg{broadcast}
	_, err = imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assertSlackDeleted(t, imp, "C01:"+ts(5), false)
	c.Msgs[0].Replies = nil
	_, err = imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assertSlackDeleted(t, imp, "C01:"+ts(5), true)
}

func TestRescanSelectionAndRetry(t *testing.T) {
	t.Parallel()
	f := testWorkspace(t)
	f.convs = f.convs[:2]
	imp, opts := testImporter(t, f)
	now := tsBase.Add(25 * time.Hour)
	imp.now = func() time.Time { return now }
	_, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	f.convs[0].Msgs, f.convs[1].Msgs = nil, nil
	opts.ChannelIDs = []string{"C01"}
	attempts := 0
	f.messagePage = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/conversations.history" && r.FormValue("oldest") == tsFormat(now.Add(-config.DefaultSlackEditRescanWindow)) {
			attempts++
			if attempts == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				return true
			}
		}
		return false
	}
	_, err = imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assert.Equal(t, 2, attempts)
	assertSlackDeleted(t, imp, "C01:"+ts(0), true)
	assertSlackDeleted(t, imp, "C02:"+ts(30), false)

	opts.ChannelIDs = nil
	opts.IncludeChannels = []string{"general", "secrets"}
	opts.ExcludeChannels = []string{"secrets"}
	_, err = imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assertSlackDeleted(t, imp, "C02:"+ts(30), false)
	opts.ExcludeChannels = nil
	_, err = imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assertSlackDeleted(t, imp, "C02:"+ts(30), true)
}

func publicRescanFixture(t *testing.T) (*fakeSlack, *Importer, ImportOptions) {
	t.Helper()
	f, imp, opts := rescanFixture(t, fakeMsg{TS: ts(0), User: "UME", Text: "first"})
	f.scopes = "channels:read,channels:history,users:read"
	f.convs = append(f.convs, &fakeConv{ID: "C02", Name: "second", Kind: "public", Members: []string{"UME"},
		Msgs: []fakeMsg{{TS: ts(1), User: "UME", Text: "second"}}})
	_, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	f.convs[0].Msgs, f.convs[1].Msgs = nil, nil
	return f, imp, opts
}

func TestRescanRetriesRefusalAfterYield(t *testing.T) {
	t.Parallel()
	f, imp, opts := publicRescanFixture(t)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	f.onHistoryReq = func(channel, cursor, oldest string) {
		if oldest != tsFormat(imp.now().Add(-config.DefaultSlackEditRescanWindow)) {
			return
		}
		if channel == "C01" {
			f.notInChannel[channel] = true
		} else {
			cancel(jobctx.ErrYieldedToWaiter)
		}
	}
	sum, err := imp.Import(ctx, opts)
	require.ErrorIs(t, err, context.Canceled)
	require.Len(t, sum.RefusedChannels, 1)
	f.mu.Lock()
	f.onHistoryReq = nil
	f.mu.Unlock()

	sum, err = imp.Import(t.Context(), opts)
	require.ErrorContains(t, err, "partial Slack sync")
	assert.Len(t, sum.RefusedChannels, 1)
	assertSlackDeleted(t, imp, "C01:"+ts(0), false)
	assertSlackDeleted(t, imp, "C02:"+ts(1), true)

	delete(f.notInChannel, "C01")
	_, err = imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assertSlackDeleted(t, imp, "C01:"+ts(0), true)
}

func TestRescanRepeatedYieldReleasesBothRooms(t *testing.T) {
	t.Parallel()
	f, imp, opts := publicRescanFixture(t)
	for attempt := range 2 {
		ctx, cancel := context.WithCancelCause(t.Context())
		f.mu.Lock()
		f.onHistoryReq = func(channel, cursor, oldest string) {
			if channel == "C02" && oldest == tsFormat(imp.now().Add(-config.DefaultSlackEditRescanWindow)) {
				cancel(jobctx.ErrYieldedToWaiter)
			}
		}
		f.mu.Unlock()
		sum, err := imp.Import(ctx, opts)
		cancel(nil)
		require.ErrorIs(t, err, context.Canceled)
		if attempt == 1 {
			assert.Zero(t, sum.ConversationsProcessed, "retry pending repair before repeating ordinary visits")
		}
	}
	assertSlackDeleted(t, imp, "C01:"+ts(0), true)
	assertSlackDeleted(t, imp, "C02:"+ts(1), false)
	f.mu.Lock()
	f.onHistoryReq = nil
	f.convs[0].Msgs = []fakeMsg{{TS: ts(1510), User: "UME", Text: "new arrival"}}
	f.convs[1].Msgs = []fakeMsg{{TS: ts(1511), User: "UME", Text: "interrupted room"}}
	f.mu.Unlock()
	imp.now = func() time.Time { return tsBase.Add(26 * time.Hour) }
	sum, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assert.Equal(t, 2, sum.ConversationsProcessed)
	assert.Equal(t, "new arrival", rescanBody(t, imp, sum.SourceID, "C01:"+ts(1510)))
	assert.Equal(t, "interrupted room", rescanBody(t, imp, sum.SourceID, "C02:"+ts(1511)))
	assertSlackDeleted(t, imp, "C02:"+ts(1), true)
}

func TestRescanResumesInterruptedPublicPass(t *testing.T) {
	t.Parallel()
	f, imp, opts := publicRescanFixture(t)
	// Each attempt has time for one ordinary visit, even at a fixed clock.
	for range 2 {
		ctx, cancel := context.WithCancelCause(t.Context())
		opts.Progress = func(line string) {
			if strings.HasPrefix(line, "conversation ") {
				cancel(jobctx.ErrYieldedToWaiter)
			}
		}
		_, err := imp.Import(ctx, opts)
		cancel(nil)
		require.ErrorIs(t, err, context.Canceled)
	}
	// Interrupt the first queued repair too. The other room gets the
	// next turn, then the interrupted repair finishes in the same pass.
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	var visits []string
	f.onHistoryReq = func(channel, cursor, oldest string) {
		if oldest == tsFormat(imp.now().Add(-config.DefaultSlackEditRescanWindow)) {
			visits = append(visits, channel)
			if len(visits) == 1 {
				cancel(jobctx.ErrYieldedToWaiter)
			}
		}
	}
	opts.Progress = func(string) { assert.Fail(t, "ordinary visit repeated") }
	_, err := imp.Import(ctx, opts)
	require.ErrorIs(t, err, context.Canceled)
	opts.Progress = nil
	_, err = imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assert.Equal(t, []string{"C01", "C02", "C01"}, visits)
	assertSlackDeleted(t, imp, "C01:"+ts(0), true)
	assertSlackDeleted(t, imp, "C02:"+ts(1), true)
}

func TestRescanWindowChangeRestartsInterruptedPublicPass(t *testing.T) {
	t.Parallel()
	f, imp, opts := rescanFixture(t, fakeMsg{TS: ts(0), User: "UME", Text: "old"})
	f.scopes = "channels:read,channels:history,users:read"
	opts.EditRescanWindow = time.Hour
	// The initial walk owes no rescan. Only a new pass can repair this room.
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	opts.Progress = func(string) { cancel(jobctx.ErrYieldedToWaiter) }
	_, err := imp.Import(ctx, opts)
	require.ErrorIs(t, err, context.Canceled)
	f.convs[0].Msgs = nil
	opts.Progress = nil
	opts.EditRescanWindow = 48 * time.Hour
	_, err = imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assertSlackDeleted(t, imp, "C01:"+ts(0), true)
}

func TestRescanReplacementUserCannotInferDeletion(t *testing.T) {
	t.Parallel()
	f, imp, opts := rescanFixture(t, fakeMsg{TS: ts(0), User: "UME", Text: "owner history"})
	sum, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	f.convs[0].Msgs = nil
	opts.SourceID, opts.UserID, opts.RevalidatePrincipal = sum.SourceID, "UBOB", true
	for range 2 { // principal revalidation, then a normal rescan
		_, err = imp.Import(t.Context(), opts)
		require.NoError(t, err)
	}
	assertSlackDeleted(t, imp, "C01:"+ts(0), false)
}
