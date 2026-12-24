package cmd

import (
	"bytes"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/attachmentpolicy"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/imessage"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

// The command must hand the archive directory and --messages-root to the
// importer, so the attachment bytes land in the configured archive.
func TestBuildImessageOptsWiresAttachmentCapture(t *testing.T) {
	for _, tc := range []struct {
		name          string
		noAttachments bool
		wantStored    bool
	}{
		{"--no-attachments stores none", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requirements := require.New(t)
			tmp := t.TempDir()
			archive, messagesRoot := filepath.Join(tmp, "archive"), filepath.Join(tmp, "Messages")
			requirements.NoError(os.MkdirAll(filepath.Join(messagesRoot, "Attachments"), 0o700))
			requirements.NoError(os.WriteFile(filepath.Join(messagesRoot, "Attachments", "voice.caf"), []byte("caffSYNTHETIC"), 0o600))
			chatPath, _ := testutil.NewIMessageAttachmentChatDB(t)

			s, err := store.Open(filepath.Join(tmp, "msgvault.db"))
			requirements.NoError(err)
			t.Cleanup(func() { _ = s.Close() })
			requirements.NoError(s.InitSchema())
			src, err := resolveImessageSource(s)
			requirements.NoError(err)

			opts, err := buildImessageOpts(slog.Default(), archive, messagesRoot, tc.noAttachments, config.IMessageConfig{}.MediaPolicy())
			requirements.NoError(err)
			client, err := imessage.NewClient(t.Context(), chatPath, opts...)
			requirements.NoError(err)
			t.Cleanup(func() { _ = client.Close() })
			_, err = client.Import(t.Context(), s, src.ID)
			requirements.NoError(err)

			var stored []string
			_ = filepath.WalkDir(archive, func(path string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					stored = append(stored, path)
				}
				return nil
			})
			if !tc.wantStored {
				assert.Empty(t, stored)
				return
			}
			requirements.Len(stored, 1)
		})
	}
}

// TestImportIMessage_NoAutoDefaultIdentity pins the documented behavior: the
// apple_messages source uses identifier "local" and the spec explicitly excludes
// this ingest path from auto-default-identity. After source creation via
// resolveImessageSource, account_identities must remain empty.
func TestImportIMessage_NoAutoDefaultIdentity(t *testing.T) {
	require := require.New(t)
	// After a successful import, account_identities has zero rows for the
	// apple_messages source. The source identifier is "local"; we never
	// auto-write because there's no per-user identifier known at source
	// creation time. Spec § Auto-default-identity § "Ingest paths that do
	// not auto-write".
	s := testutil.NewSQLiteTestStoreAt(t, filepath.Join(t.TempDir(), "msgvault.db"))

	src, err := resolveImessageSource(s)
	require.NoError(err, "resolveImessageSource")

	rows, err := s.ListAccountIdentities(src.ID)
	require.NoError(err, "ListAccountIdentities")
	assert.Empty(t, rows, "expected no account_identities rows for apple_messages source")
}

func TestResolveImessageSource(t *testing.T) {
	tests := []struct {
		name           string
		seedSources    []struct{ sourceType, identifier string }
		wantIdentifier string
	}{
		{
			name:           "no existing sources — creates local",
			seedSources:    nil,
			wantIdentifier: localValue,
		},
		{
			name: "only local exists — reuses local",
			seedSources: []struct{ sourceType, identifier string }{
				{"apple_messages", localValue},
			},
			wantIdentifier: localValue,
		},
		{
			name: "only legacy exists — reuses legacy",
			seedSources: []struct{ sourceType, identifier string }{
				{"apple_messages", "+15551234567"},
			},
			wantIdentifier: "+15551234567",
		},
		{
			name: "both legacy and local — prefers legacy",
			seedSources: []struct{ sourceType, identifier string }{
				{"apple_messages", localValue},
				{"apple_messages", "+15551234567"},
			},
			wantIdentifier: "+15551234567",
		},
		{
			name: "multiple legacy — picks first non-local",
			seedSources: []struct{ sourceType, identifier string }{
				{"apple_messages", localValue},
				{"apple_messages", "alice@icloud.com"},
				{"apple_messages", "+15551234567"},
			},
			// ListSources returns sorted by identifier;
			// +15551234567 sorts before alice@icloud.com
			wantIdentifier: "+15551234567",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require := require.New(t)
			s, err := store.Open(":memory:")
			require.NoError(err)
			defer func() { _ = s.Close() }()

			require.NoError(s.InitSchema())

			for _, seed := range tt.seedSources {
				_, err := s.GetOrCreateSource(
					seed.sourceType, seed.identifier,
				)
				require.NoError(err, "seed source %q", seed.identifier)
			}

			src, err := resolveImessageSource(s)
			require.NoError(err, "resolveImessageSource")
			assert.Equal(t, tt.wantIdentifier, src.Identifier, "identifier")
		})
	}
}

// restoreImessageFlags returns the flags a test sets through the root command
// to their registered defaults and resets the command's output and arguments.
func restoreImessageFlags(t *testing.T) {
	t.Helper()
	canonical, _, err := rootCmd.Find([]string{"import", "imessage"})
	require.NoError(t, err)
	t.Cleanup(func() {
		for _, flags := range []*pflag.FlagSet{rootCmd.PersistentFlags(), importImessageCmd.Flags(), canonical.Flags()} {
			flags.VisitAll(func(flag *pflag.Flag) {
				_ = flag.Value.Set(flag.DefValue)
				flag.Changed = false
			})
		}
		rootCmd.SetArgs(nil)
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
	})
}

// runImessageImport runs the real command in its daemon subprocess role
// against a temporary home holding config.toml.
func runImessageImport(t *testing.T, home string, args ...string) {
	t.Helper()
	output, err := executeImessageImport(t, home, args...)
	require.NoError(t, err, output)
}

func executeImessageImport(t *testing.T, home string, args ...string) (string, error) {
	t.Helper()
	restoreImessageFlags(t)
	t.Setenv(daemonCLISubprocessEnv, strconv.Itoa(os.Getppid()))
	rootCmd.SetArgs(append([]string{"--home", home, "import", "imessage"}, args...))
	done := captureStdout(t)
	err := executeRootContext(t.Context(), rootCmd)
	output := done()
	return output, err
}

func TestManualImessageImportUsesScheduledConfig(t *testing.T) {
	for _, explicitPath := range []bool{true, false} {
		name := "configured database"
		if explicitPath {
			name = "flag overrides configured database"
		}
		t.Run(name, func(t *testing.T) {
			assert, require := assert.New(t), require.New(t)
			home := t.TempDir()
			path, chat := testutil.NewIMessageChatDB(t)
			_, err := chat.ExecContext(t.Context(), `CREATE TABLE attachment (filename TEXT);
 CREATE TABLE message_attachment_join (message_id INTEGER, attachment_id INTEGER);
 INSERT INTO message (date, text, is_from_me) VALUES (700000000, 'outgoing', 1)`)
			require.NoError(err)
			cfg := config.NewDefaultConfig()
			cfg.Data.DataDir = home
			cfg.Analytics.AutoBuildCache = false
			cfg.IMessage.DBPath = path
			cfg.IMessage.Me = "owner@example.test"
			st := testutil.NewSQLiteTestStoreAt(t, cfg.DatabaseDSN())
			ctx := testInvocationContext(t.Context(), cfg, invocationOptions{})
			require.NoError(runScheduledIMessage(ctx, st, cfg.IMessage))
			var owner string
			require.NoError(st.DB().QueryRowContext(t.Context(), `SELECT p.email_address FROM messages m JOIN participants p ON p.id = m.sender_id WHERE m.source_message_id = '1'`).Scan(&owner))
			assert.Equal("owner@example.test", owner)
			require.NoError(st.Close())

			if explicitPath {
				cfg.IMessage.DBPath = filepath.Join(home, "unused-chat.db")
			}
			require.NoError(os.WriteFile(filepath.Join(home, "config.toml"), fmt.Appendf(nil,
				"[analytics]\nauto_build_cache = false\n[imessage]\ndb_path = %q\nme = %q\n", cfg.IMessage.DBPath, cfg.IMessage.Me), 0o600))

			args := []string{"--no-attachments"}
			if explicitPath {
				args = append(args, "--db-path", path)
			}
			restoreImessageFlags(t)
			t.Setenv(daemonCLISubprocessEnv, strconv.Itoa(os.Getppid()))
			rootCmd.SetArgs(append([]string{"--home", home, "import-imessage"}, args...))
			done := captureStdout(t)
			err = executeRootContext(t.Context(), rootCmd)
			output := done()
			require.NoError(err, output)
			st, err = store.Open(cfg.DatabaseDSN())
			require.NoError(err)
			t.Cleanup(func() { _ = st.Close() })
			require.NoError(st.DB().QueryRowContext(t.Context(), `SELECT p.email_address FROM messages m JOIN participants p ON p.id = m.sender_id WHERE m.source_message_id = '1'`).Scan(&owner))
			assert.Equal("owner@example.test", owner)
		})
	}
}

// Config limits and --max-media-mb must both reach the importer through the
// command. Dropping either from the policy handoff leaves the attachment
// stored and fails the case that sets it.
func TestImessageMediaLimitsChangeStoredAttachments(t *testing.T) {
	for _, tc := range []struct {
		name  string
		toml  string
		flags []string
		state attachmentpolicy.DownloadState
	}{
		{"config size cap", "[imessage]\nmax_media_mb = 1\n", nil, attachmentpolicy.StateSkipped},
		{"flag raises config cap", "[imessage]\nmax_media_mb = 1\n", []string{"--max-media-mb=5"}, attachmentpolicy.StateStored},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert, require := assert.New(t), require.New(t)
			home := t.TempDir()
			require.NoError(os.WriteFile(filepath.Join(home, "config.toml"), []byte(tc.toml), 0o600))
			chatPath, chat := testutil.NewIMessageAttachmentChatDB(t)
			_, err := chat.ExecContext(t.Context(), `UPDATE attachment SET total_bytes=?`, 2<<20)
			require.NoError(err)
			root := t.TempDir()
			require.NoError(os.MkdirAll(filepath.Join(root, "Attachments"), 0o700))
			require.NoError(os.WriteFile(filepath.Join(root, "Attachments", "voice.caf"), make([]byte, 2<<20), 0o600))

			runImessageImport(t, home, append([]string{"--db-path", chatPath, "--messages-root", root}, tc.flags...)...)

			st, err := store.Open(filepath.Join(home, "msgvault.db"))
			require.NoError(err)
			t.Cleanup(func() { _ = st.Close() })
			src, err := resolveImessageSource(st)
			require.NoError(err)
			var messageID int64
			require.NoError(st.DB().QueryRowContext(t.Context(), st.Rebind(
				`SELECT id FROM messages WHERE source_id=? AND source_message_id=?`), src.ID, "1").Scan(&messageID))
			refs, err := st.MessageIMessageAttachmentsContext(t.Context(), messageID)
			require.NoError(err)
			require.Len(refs, 1)
			ref := refs["imessage:1"]
			assert.Equal(tc.state, ref.State)
			if tc.state == attachmentpolicy.StateStored {
				assert.FileExists(filepath.Join(home, "attachments", ref.StoragePath))
			}
		})
	}
}

// A bad --max-media-mb fails in PreRunE, so the archive is never created.
func TestImessageMaxMediaMBRejectedBeforeStoreOpens(t *testing.T) {
	for name, flag := range map[string]string{
		"negative":        "--max-media-mb=-1",
		"overflows bytes": "--max-media-mb=9223372036854775807",
	} {
		t.Run(name, func(t *testing.T) {
			assert, require := assert.New(t), require.New(t)
			restoreImessageFlags(t)
			home := t.TempDir()
			var output bytes.Buffer
			rootCmd.SetOut(&output)
			rootCmd.SetErr(&output)
			rootCmd.SetArgs([]string{"--home", home, "import-imessage", "--db-path", filepath.Join(home, "chat.db"), flag})

			err := executeRootContext(t.Context(), rootCmd)
			require.Error(err)
			require.ErrorContains(err, "--max-media-mb")
			assert.Equal(2, ExitCode(err), "a bad flag returns usage exit code")
			assert.Contains(output.String(), "hint:", "a bad flag prints recovery guidance")
			assert.NoFileExists(filepath.Join(home, "msgvault.db"))
		})
	}
}

func TestImportImessageCLIRefusesDifferentChatDB(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	home := t.TempDir()
	require.NoError(os.WriteFile(filepath.Join(home, "config.toml"), []byte("[analytics]\nauto_build_cache = false\n"), 0o600))

	pathA, chatA := testutil.NewIMessageChatDB(t)
	_, err := chatA.ExecContext(t.Context(), `INSERT INTO message (guid, date, text) VALUES ('guid-a', 700000000, 'original from A')`)
	require.NoError(err)

	pathB, chatB := testutil.NewIMessageChatDB(t)
	_, err = chatB.ExecContext(t.Context(), `INSERT INTO message (guid, date, text) VALUES ('guid-b', 710000000, 'unrelated from B')`)
	require.NoError(err)

	runImessageImport(t, home, "--no-attachments", "--db-path", pathA)

	restoreImessageFlags(t)
	t.Setenv(daemonCLISubprocessEnv, strconv.Itoa(os.Getppid()))
	rootCmd.SetArgs([]string{"--home", home, "import-imessage", "--no-attachments", "--db-path", pathB})
	done := captureStdout(t)
	err = executeRootContext(t.Context(), rootCmd)
	_ = done()
	require.ErrorIs(err, imessage.ErrSourceIdentityMismatch)
	assert.Contains(err.Error(), "ROWID 1")
	assert.Contains(err.Error(), "guid-a")
	assert.Contains(err.Error(), "guid-b")

	st, err := store.Open(filepath.Join(home, "msgvault.db"))
	require.NoError(err)
	t.Cleanup(func() { _ = st.Close() })
	src, err := resolveImessageSource(st)
	require.NoError(err)
	var body string
	require.NoError(st.DB().QueryRowContext(t.Context(), `SELECT b.body_text FROM messages m JOIN message_bodies b ON b.message_id = m.id WHERE m.source_id = ? AND m.source_message_id = '1'`, src.ID).Scan(&body))
	assert.Equal("original from A", body)
	run, err := st.GetLatestSync(src.ID)
	require.NoError(err)
	assert.Equal(store.SyncStatusFailed, run.Status)
}

func TestImportImessageNoBuildCacheSkipsCacheRefresh(t *testing.T) {
	home := t.TempDir()
	path, chat := testutil.NewIMessageChatDB(t)
	_, err := chat.ExecContext(t.Context(), `
		INSERT INTO chat VALUES ('any;-;synthetic', NULL, 'peer@example.test');
		INSERT INTO message VALUES ('synthetic-1', 'hello', NULL, 725760000000000000, 0, 'SMS', 0, NULL);
		INSERT INTO chat_message_join VALUES (1, 1);
	`)
	require.NoError(t, err)

	runImessageImport(t, home, "--no-attachments", "--no-build-cache", "--db-path", path)

	readiness, err := query.InspectCacheReadiness(filepath.Join(home, "analytics"))
	require.NoError(t, err)
	assert.Equal(t, query.CacheAbsent, readiness, "--no-build-cache must skip creating the analytics cache")

	st, err := store.Open(filepath.Join(home, "msgvault.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	var count int
	require.NoError(t, st.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM messages`).Scan(&count))
	assert.Equal(t, 1, count)
}

func TestTapbackCleanupCLI(t *testing.T) {
	for _, merge := range []bool{false, true} {
		t.Run(fmt.Sprintf("merge=%t", merge), func(t *testing.T) {
			ctx := t.Context()
			home := t.TempDir()
			path, chat := testutil.NewIMessageChatDB(t)
			cfg := config.NewDefaultConfig()
			cfg.Data.DataDir = home
			require.NoError(t, os.WriteFile(filepath.Join(home, "config.toml"), fmt.Appendf(nil, "[imessage]\ndb_path = %q\n", path), 0600))
			st := testutil.NewSQLiteTestStoreAt(t, cfg.DatabaseDSN())
			expectCacheFailure := false
			run := func(args ...string) string {
				var output string
				t.Run("cleanup", func(t *testing.T) {
					var err error
					output, err = executeImessageImport(t, home, append([]string{"--clean-tapbacks"}, args...)...)
					if expectCacheFailure {
						require.ErrorContains(t, err, "visibility changes committed, but analytics refresh failed")
						require.ErrorContains(t, err, "msgvault build-cache --full-rebuild")
					} else {
						require.NoError(t, err, output)
					}
				})
				return output
			}
			assert.Contains(t, run("--db-path", path), "No iMessage source")
			sources, err := st.ListSourcesContext(ctx, sourceTypeAppleMessages)
			require.NoError(t, err)
			assert.Empty(t, sources)
			dest, err := st.GetOrCreateSource(sourceTypeAppleMessages, "destination")
			require.NoError(t, err)
			src, err := st.GetOrCreateSource(sourceTypeAppleMessages, "original")
			require.NoError(t, err)
			emptyPath, emptyChat := testutil.NewIMessageChatDB(t)
			testutil.AddIMessageTapbackColumns(t, emptyChat)
			unverified := run("--db-path", emptyPath)
			assert.Contains(t, unverified, fmt.Sprintf("iMessage source %d (original)", src.ID))
			assert.Contains(t, unverified, "No verified overlap")
			assert.Contains(t, unverified, fmt.Sprintf("--source-id %d", dest.ID))
			_, err = chat.ExecContext(ctx, `INSERT INTO message(guid,date,text) VALUES('photo',700000000,'Photo'),('heart',700000001,'Loved photo'),('other',700000002,'Other');
 UPDATE message SET is_from_me=1 WHERE ROWID=3;
 INSERT INTO chat VALUES('chat','','chat');
 INSERT INTO chat_message_join VALUES(1,1),(1,2),(1,3)`)
			require.NoError(t, err)
			c, err := imessage.NewClient(ctx, path)
			require.NoError(t, err)
			t.Cleanup(func() { _ = c.Close() })
			_, err = c.ImportWithProgress(ctx, st, src.ID, nil)
			require.NoError(t, err)
			require.NoError(t, c.Close())
			for _, apply := range []bool{false, true} {
				t.Run(fmt.Sprintf("missing_columns_apply=%t", apply), func(t *testing.T) {
					output, err := executeImessageImport(t, home, "--clean-tapbacks", "--db-path", path, fmt.Sprintf("--apply=%t", apply))
					require.ErrorContains(t, err, "column")
					assert.NotContains(t, output, "Would hide")
					assert.NotContains(t, output, "Hid ")
					var visible, reactions int
					require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT
 (SELECT COUNT(*) FROM messages WHERE deleted_at IS NULL), (SELECT COUNT(*) FROM reactions)`).Scan(&visible, &reactions))
					assert.Equal(t, 3, visible)
					assert.Zero(t, reactions)
				})
			}
			testutil.AddIMessageTapbackColumns(t, chat)
			_, err = chat.ExecContext(ctx, `UPDATE message SET associated_message_guid='photo',associated_message_type=2000,is_from_me=1 WHERE ROWID=2`)
			require.NoError(t, err)
			assert.Contains(t, run("--db-path", path), "Keep (sender mismatch): 1")
			_, err = chat.ExecContext(ctx, `UPDATE message SET is_from_me=0 WHERE ROWID=2`)
			require.NoError(t, err)
			_, err = st.DB().ExecContext(ctx, `UPDATE messages SET delete_batch_id='dedup-other',deleted_at=CURRENT_TIMESTAMP WHERE source_message_id='3'`)
			require.NoError(t, err)
			report := run("--db-path", path)
			assert.Contains(t, report, "Would hide 1")
			assert.Contains(t, report, "Hide (final reaction): 1")
			assert.Contains(t, report, "Missing source rows are excluded")
			var count int
			require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM reactions").Scan(&count))
			assert.Zero(t, count)
			args := []string{"--apply", "--db-path", path}
			if merge {
				args = append(args, "--no-build-cache")
			} else {
				require.NoError(t, os.WriteFile(cfg.AnalyticsDir(), []byte("blocked"), 0600))
				expectCacheFailure = true
			}
			output := run(args...)
			expectCacheFailure = false
			require.Contains(t, output, "Hid 1")
			batch := regexp.MustCompile(`tapbacks-[0-9]{8}-[0-9]{6}-[0-9a-f]{8}`).FindString(output)
			require.NotEmpty(t, batch)
			assert.Contains(t, output, "Undo: msgvault import imessage --clean-tapbacks --undo "+batch)
			if !merge {
				// A no-op must skip the blocked analytics cache.
				assert.Contains(t, run("--apply", "--db-path", path), "Hid 0")
			}
			require.NoError(t, chat.Close())
			require.NoError(t, os.Remove(path))
			_, err = st.GetOrCreateSource(sourceTypeAppleMessages, "newer")
			require.NoError(t, err)
			if merge {
				_, err = st.MergeSourcesContext(ctx, store.MergeSourcesRequest{FromSourceID: src.ID, IntoSourceID: dest.ID})
				require.NoError(t, err)
			}
			undo := []string{"--undo", batch}
			if merge {
				undo = append(undo, "--no-build-cache")
			} else {
				expectCacheFailure = true
			}
			assert.Contains(t, run(undo...), "Restored 1")
			if !merge {
				expectCacheFailure = false
				assert.Contains(t, run(undo...), "No hidden messages matched batch "+batch)
			}
			require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM messages WHERE deleted_at IS NOT NULL AND delete_batch_id='dedup-other'").Scan(&count))
			assert.Equal(t, 1, count)
		})
	}
}

func TestTapbackCleanupSelectOlderSource(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	st := testutil.NewSQLiteTestStoreAt(t, filepath.Join(home, "msgvault.db"))
	seed := func(name string) (int64, string) {
		t.Helper()
		src, err := st.GetOrCreateSource(sourceTypeAppleMessages, name)
		require.NoError(t, err)
		path, chat := testutil.NewIMessageChatDB(t)
		_, err = chat.ExecContext(ctx, `INSERT INTO message(guid,date,text) VALUES
 (?,700000000,'Photo'), (?,700000001,'Loved photo')`, name+"-photo", name+"-heart")
		require.NoError(t, err)
		c, err := imessage.NewClient(ctx, path)
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })
		summary, err := c.ImportWithProgress(ctx, st, src.ID, nil)
		require.NoError(t, err)
		require.Equal(t, 2, summary.MessagesAdded)
		testutil.AddIMessageTapbackColumns(t, chat)
		_, err = chat.ExecContext(ctx, `UPDATE message SET associated_message_guid=?, associated_message_type=2000 WHERE ROWID=2`, name+"-photo")
		require.NoError(t, err)
		return src.ID, path
	}
	older, path := seed("older")
	newer, _ := seed("newer")
	args := []string{"--clean-tapbacks", "--source-id", strconv.FormatInt(older, 10), "--db-path", path}
	t.Run("preview", func(t *testing.T) {
		output, err := executeImessageImport(t, home, args...)
		require.NoError(t, err)
		assert.Contains(t, output, fmt.Sprintf("iMessage source %d (older)", older))
		assert.Contains(t, output, "Would hide 1")
	})
	output, err := executeImessageImport(t, home, append(args, "--apply", "--no-build-cache")...)
	require.NoError(t, err)
	assert.Contains(t, output, "Hid 1")
	for _, id := range []int64{older, newer} {
		var hidden bool
		require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL FROM messages
 WHERE source_id=? AND source_message_id='2'`, id).Scan(&hidden))
		assert.Equal(t, id == older, hidden, "source %d", id)
	}
}

func TestTapbackCleanupUnavailableSource(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	st := testutil.NewSQLiteTestStoreAt(t, filepath.Join(home, "msgvault.db"))
	active, err := st.GetOrCreateSource(sourceTypeAppleMessages, "active")
	require.NoError(t, err)
	retired, err := st.GetOrCreateSource(sourceTypeAppleMessages, "retired")
	require.NoError(t, err)
	_, err = st.MergeSourcesContext(ctx, store.MergeSourcesRequest{FromSourceID: retired.ID, IntoSourceID: active.ID})
	require.NoError(t, err)
	other, err := st.GetOrCreateSource("gmail", "other@example.test")
	require.NoError(t, err)
	for _, id := range []int64{retired.ID, other.ID, other.ID + 1} {
		t.Run(strconv.FormatInt(id, 10), func(t *testing.T) {
			_, err := executeImessageImport(t, home, "--clean-tapbacks", "--source-id", strconv.FormatInt(id, 10),
				"--db-path", filepath.Join(home, "missing.db"))
			require.ErrorContains(t, err, "not an active Apple Messages source")
		})
	}
}

func TestTapbackCleanupFlags(t *testing.T) {
	t.Run("reject separated false", func(t *testing.T) {
		restoreImessageFlags(t)
		cmd := importImessageCmd
		require.NoError(t, cmd.ParseFlags([]string{"--clean-tapbacks", "--apply", "false"}))
		require.Error(t, cmd.ValidateArgs(cmd.Flags().Args()))
	})
	t.Run("explicit false keeps preview", func(t *testing.T) {
		restoreImessageFlags(t)
		cmd := importImessageCmd
		require.NoError(t, cmd.ParseFlags([]string{"--clean-tapbacks", "--apply=false"}))
		require.NoError(t, cmd.ValidateArgs(cmd.Flags().Args()))
		require.NoError(t, validateImessageFlags(cmd, cmd.Flags().Args()))
		assert.False(t, applyTapbacks)
	})
	for _, args := range [][]string{
		{"--source-id=1"},
		{"--clean-tapbacks", "--source-id=0"},
		{"--clean-tapbacks", "--apply", "--source-id=-1"},
		{"--clean-tapbacks", "--source-id=1", "--undo", "batch"},
		{"--apply"}, {"--undo", "batch"}, {"--clean-tapbacks", "--apply", "--undo", "batch"},
		{"--clean-tapbacks", "--limit=1"}, {"--clean-tapbacks", "--after=2020-01-01"},
	} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			restoreImessageFlags(t)
			require.NoError(t, importImessageCmd.ParseFlags(args))
			require.Error(t, validateImessageFlags(importImessageCmd, nil))
		})
	}
}

func TestTapbackCleanupPartialWrite(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	path, chat := testutil.NewIMessageChatDB(t)
	_, err := chat.ExecContext(ctx, `INSERT INTO message(guid,date,text) VALUES
 ('first',700000000,'first'),('second',700000001,'second'),('one',700000002,'Loved first'),('two',700000003,'Loved second')`)
	require.NoError(t, err)
	st := testutil.NewSQLiteTestStoreAt(t, filepath.Join(home, "msgvault.db"))
	src, err := st.GetOrCreateSource(sourceTypeAppleMessages, "original")
	require.NoError(t, err)
	c, err := imessage.NewClient(ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	_, err = c.ImportWithProgress(ctx, st, src.ID, nil)
	require.NoError(t, err)
	testutil.AddIMessageTapbackColumns(t, chat)
	_, err = chat.ExecContext(ctx, `UPDATE message SET associated_message_guid=CASE guid WHEN 'one' THEN 'first' ELSE 'second' END,associated_message_type=2000 WHERE ROWID>2`)
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, `CREATE TRIGGER fail_second BEFORE INSERT ON reactions WHEN EXISTS(SELECT 1 FROM reactions)
 BEGIN SELECT RAISE(ABORT,'second target failed'); END`)
	require.NoError(t, err)
	args := []string{"--clean-tapbacks", "--db-path", path, "--apply", "--no-build-cache"}
	checkFailure := func(reason string, saved int) {
		t.Helper()
		_, err := executeImessageImport(t, home, args...)
		require.ErrorContains(t, err, reason)
		require.ErrorContains(t, err, "saved reaction data on 1")
		require.ErrorContains(t, err, "rerun the same --apply")
		var visible, reactions int
		require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM messages WHERE deleted_at IS NULL").Scan(&visible))
		require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM reactions").Scan(&reactions))
		assert.Equal(t, 4, visible)
		require.Equal(t, saved, reactions)
	}
	checkFailure("second target failed", 1)
	_, err = st.DB().ExecContext(ctx, `DROP TRIGGER fail_second;
 CREATE TRIGGER fail_hide BEFORE UPDATE OF deleted_at ON messages BEGIN SELECT RAISE(ABORT,'hide failed'); END`)
	require.NoError(t, err)
	checkFailure("hide failed", 2)
	_, err = st.DB().ExecContext(ctx, "DROP TRIGGER fail_hide")
	require.NoError(t, err)
	output, err := executeImessageImport(t, home, args...)
	require.NoError(t, err)
	assert.Contains(t, output, "Hid 2")
}
