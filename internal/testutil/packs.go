package testutil

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/packstore"
	"go.kenn.io/msgvault/internal/store/packcatalog"
)

// NewPackMaintainer creates a temporary pack store and closes it after the test.
func NewPackMaintainer(t *testing.T, st packcatalog.Database) (packstore.Layout, *packcatalog.Catalog, *packstore.Maintainer) {
	t.Helper()
	layout, err := packstore.NewLayout(t.TempDir(), packstore.LayoutOptions{Staging: packstore.StagingSameDirectory})
	require.NoError(t, err)
	catalog := packcatalog.NewMaintenance(st, layout.Root())
	m, err := packstore.NewMaintainer(catalog, layout, packstore.MaintainerOptions{})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, m.Close()) })
	return layout, catalog, m
}
