package whatsapp

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestImportAndroidReactions(t *testing.T) {
	original := []string{"👍", "🎉"}
	for _, tc := range []struct {
		name    string
		change  string
		want    []string
		added   int64
		wantErr string
	}{
		{
			name: "changed and removed",
			change: `UPDATE message_add_on_reaction SET reaction = '❤️' WHERE message_add_on_row_id = 1;
				DELETE FROM message_add_on_reaction WHERE message_add_on_row_id = 2`,
			want:  []string{"❤️"},
			added: 1,
		},
		{
			name:   "all removed",
			change: `DELETE FROM message_add_on_reaction`,
		},
		{
			name:   "missing table",
			change: `DROP TABLE message_add_on_reaction`,
			want:   original,
		},
		{
			name:    "failed query",
			change:  `ALTER TABLE message_add_on_reaction DROP COLUMN sender_timestamp`,
			want:    original,
			wantErr: "fetch reactions",
		},
		{
			name: "partial read",
			change: `UPDATE message_add_on_reaction SET reaction = '❤️' WHERE message_add_on_row_id = 1;
				UPDATE message_add_on_reaction SET sender_timestamp = 'invalid' WHERE message_add_on_row_id = 2`,
			want:    original,
			wantErr: "scan reaction",
		},
		{
			name:   "missing sender",
			change: `DELETE FROM jid WHERE _id = 4`,
			want:   original,
			added:  1,
		},
		{
			name: "unresolved reactor",
			change: `UPDATE message_add_on_reaction SET reaction = '❤️' WHERE message_add_on_row_id = 1;
				UPDATE jid SET server = 'lid' WHERE _id = 4`,
			want:  []string{"👍", "🎉", "❤️"},
			added: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			path := createGroupParticipantsImportFixture(t, func(db *sql.DB) {
				_, err := db.ExecContext(ctx, `
					DELETE FROM message WHERE _id = 200;
					DELETE FROM chat WHERE _id = 20;
					CREATE TABLE message_add_on (_id INTEGER PRIMARY KEY, parent_message_row_id INTEGER, sender_jid_row_id INTEGER);
					CREATE TABLE message_add_on_reaction (message_add_on_row_id INTEGER PRIMARY KEY, reaction TEXT, sender_timestamp INTEGER);
					INSERT INTO message_add_on VALUES (1, 100, NULL), (2, 100, 4);
					INSERT INTO message_add_on_reaction VALUES (1, '👍', 1700000001000), (2, '🎉', 1700000002000);`)
				require.NoError(t, err)
			})
			st := testutil.NewTestStore(t)
			opts := DefaultOptions()
			opts.Phone = "+12025550123"
			check := func(want []string, added int64, wantErr string) {
				t.Helper()
				progress := &importProgressRecorder{}
				summary, err := NewImporter(st, progress).Import(ctx, path, opts)
				require.NoError(t, err)
				assert.Equal(t, int64(1), summary.MessagesAdded)
				assert.Equal(t, added, summary.ReactionsAdded)
				if wantErr == "" {
					assert.Empty(t, progress.errors)
				} else {
					require.Len(t, progress.errors, 1)
					assert.Contains(t, progress.errors[0], wantErr)
				}
				assert.Equal(t, int64(len(progress.errors)), summary.Errors)

				rows, err := st.DB().QueryContext(ctx, "SELECT reaction_value FROM reactions")
				require.NoError(t, err)
				defer func() { require.NoError(t, rows.Close()) }()
				var got []string
				for rows.Next() {
					var value string
					require.NoError(t, rows.Scan(&value))
					got = append(got, value)
				}
				require.NoError(t, rows.Err())
				assert.ElementsMatch(t, want, got)
			}
			if tc.name == "unresolved reactor" {
				db, err := sql.Open("sqlite3", path)
				require.NoError(t, err)
				_, err = db.ExecContext(ctx, `UPDATE jid SET server = 'lid' WHERE _id = 4`)
				require.NoError(t, err)
				check([]string{"👍"}, 1, "")
				_, err = db.ExecContext(ctx, `UPDATE jid SET server = 's.whatsapp.net' WHERE _id = 4`)
				require.NoError(t, err)
				require.NoError(t, db.Close())
			}
			check(original, 2, "")
			db, err := sql.Open("sqlite3", path)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, tc.change)
			require.NoError(t, db.Close())
			require.NoError(t, err)

			check(tc.want, tc.added, tc.wantErr)
			check(tc.want, tc.added, tc.wantErr) // Reimport the same backup unchanged.
		})
	}
}
