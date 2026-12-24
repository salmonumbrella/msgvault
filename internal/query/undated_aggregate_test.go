package query_test

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/cachebuild"
	"go.kenn.io/msgvault/internal/importer"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/email"
)

func TestImportEMLUndatedLists(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	path := filepath.Join(root, "archive.db")
	st := testutil.NewSQLiteTestStoreAt(t, path)
	importMail := func(account string, messages ...[]byte) int64 {
		t.Helper()
		dir := t.TempDir()
		box := filepath.Join(dir, "Inbox.mailbox")
		require.NoError(t, os.Mkdir(box, 0o700))
		for i, message := range messages {
			require.NoError(t, os.WriteFile(filepath.Join(box, strconv.Itoa(i)+".eml"), message, 0o600))
		}
		summary, err := importer.ImportEMLDir(ctx, st, dir, importer.EMLImportOptions{
			SourceType: "eml", Identifier: account, AttachmentsDir: filepath.Join(root, "attachments"),
		})
		require.NoError(t, err)
		require.Equal(t, int64(len(messages)), summary.MessagesAdded)
		return summary.SourceID
	}
	dated := email.NewMessage().From("ann@a.example").Bytes()
	source := importMail("first@example.com", dated,
		email.NewMessage().From("bob@b.example").Date("").Bytes())
	extra := email.NewMessage().From("ann@a.example").Date("").Bytes()
	importMail("second@example.com", extra)
	analytics := filepath.Join(root, "analytics")
	_, err := cachebuild.Build(ctx, path, analytics, true)
	require.NoError(t, err)
	engine, err := query.NewDuckDBEngine(ctx, analytics, path, st.DB())
	require.NoError(t, err)
	t.Cleanup(func() { _ = engine.Close() })

	views := []query.ViewType{query.ViewSenders, query.ViewDomains}
	for _, view := range views {
		rows, err := engine.Aggregate(ctx, view, query.AggregateOptions{})
		require.NoError(t, err)
		require.Len(t, rows, 1, "default cached %v excludes undated mail", view)
		assert.Equal(t, int64(1), rows[0].Count)

		rows, err = engine.Aggregate(ctx, view, query.AggregateOptions{IncludeUndated: true, Limit: 1})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, int64(2), rows[0].Count)
		assert.Equal(t, int64(len(dated)+len(extra)), rows[0].TotalSize)
		assert.Equal(t, int64(2), rows[0].TotalUnique)

		rows, err = engine.Aggregate(ctx, view, query.AggregateOptions{IncludeUndated: true, SourceID: &source})
		require.NoError(t, err)
		require.Len(t, rows, 2)
		for _, row := range rows {
			assert.Equal(t, int64(1), row.Count)
		}

		rows, err = engine.Aggregate(ctx, view, query.AggregateOptions{IncludeUndated: true, SearchQuery: "b.example"})
		require.NoError(t, err)
		assert.Empty(t, rows)
	}

	// Legacy archives can contain bytes that today's importer sanitizes.
	importMail("legacy@example.com", email.NewMessage().From("cam@c.example").Date("").Bytes())
	_, err = st.DB().ExecContext(ctx, "UPDATE participants SET email_address = ? WHERE email_address = ?", "bob\xff@b.example", "bob@b.example")
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, "UPDATE participants SET domain = ? WHERE email_address = ?", "c\xff.example", "cam@c.example")
	require.NoError(t, err)
	for view, want := range map[query.ViewType][]string{
		query.ViewSenders: {"ann@a.example", "bob\ufffd@b.example", "cam@c.example"},
		query.ViewDomains: {"a.example", "b.example", "c\ufffd.example"},
	} {
		rows, err := engine.Aggregate(ctx, view, query.AggregateOptions{IncludeUndated: true})
		if assert.NoError(t, err, "view %v", view) {
			var keys []string
			for _, row := range rows {
				keys = append(keys, row.Key)
			}
			assert.ElementsMatch(t, want, keys)
		}
	}
}
