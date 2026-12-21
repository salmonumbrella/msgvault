//go:build cgo

package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil/sqlobserve"
)

func TestBeeperReceiptPageBatchesMetadata(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, observer := sqlobserve.OpenFile(t, filepath.Join(t.TempDir(), "receipts.db")+testSQLiteParams, nil)
	dialect := &SQLiteDialect{}
	st := &Store{db: newLoggedDB(db, dialect.Rebind), dialect: dialect}
	require.NoError(t, st.InitSchema())
	seedLiveMessages(t, st, 2)
	ids := []string{"m1", "m2"}
	metadata := sql.NullString{String: `{"provider":"beeper"}`, Valid: true}
	require.NoError(t, st.SetMessageMetadataContext(ctx, 1, metadata))

	observer.Reset()
	page, err := st.StoredMessagesContext(ctx, 1, BeeperRawFormat, ids)
	require.NoError(t, err)
	require.Len(t, observer.Statements(), 1)
	require.Len(t, page, len(ids))
	require.Equal(t, metadata, page["m1"].Metadata)

	observer.Reset()
	batch, err := st.MessageMetadataBatch(ctx, 1, ids)
	require.NoError(t, err)
	require.Len(t, observer.Statements(), 1)
	require.Len(t, batch, len(ids))
	require.Equal(t, metadata, batch["m1"].Metadata)
}
