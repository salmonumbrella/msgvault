package store

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store/carddavrecord"
	"go.kenn.io/msgvault/internal/store/carddavrepo"
)

func TestImportedDetailLifeCycle(t *testing.T) {
	st, book, generation := newBoundRetiredContactStore(t)
	ctx := t.Context()
	require.NoError(t, st.SetCardDAVBookRolesContext(ctx, book.ID, CardDAVBookRoles{IsSubscribed: true}, nil))
	for i, name := range []string{"Ada", "Bea"} {
		books, err := carddavrepo.New(st.Core()).ListAddressBooks(ctx, carddavrecord.AllAccounts)
		require.NoError(t, err)
		body := fmt.Sprintf("BEGIN:VCARD\r\nVERSION:4.0\r\nUID:ada\r\nFN:%[1]s\r\nEMAIL:%[1]s@example.test\r\nADR:;;%[1]s Lane;;;;\r\nEND:VCARD\r\n", name)
		card := carddavrecord.RemoteResource{Href: book.CanonicalURL + "ada.vcf", RemoteUID: "ada", RemoteBody: []byte(body), SemanticHash: name, RemoteETag: name, DisplayName: name}
		_, err = st.ApplyCardDAVSyncPlanContext(ctx, carddavrecord.SyncPlan{AddressBookID: book.ID, ConnectionGeneration: generation, SyncRevision: books[0].SyncRevision, Upserts: []carddavrecord.RemoteResource{card}})
		require.NoError(t, err)
		for _, rule := range importedTables {
			t.Run(name+"/"+rule.table, func(t *testing.T) {
				var total, active int
				require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*), COUNT(*) FILTER (WHERE superseded_at IS NULL) FROM "+rule.table+" WHERE source='carddav_import'").Scan(&total, &active))
				require.Equal(t, i+1, total)
				require.Equal(t, 1, active)
			})
		}
	}
}
