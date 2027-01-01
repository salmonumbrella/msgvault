package backupapp_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/backup"
	"go.kenn.io/msgvault/internal/backupapp"
)

func manifest(id, parent, created string, depth int) *backup.Manifest {
	m := &backup.Manifest{SnapshotID: id, ParentID: parent, CreatedAt: created}
	m.DB.MapChainDepth = depth
	return m
}

func TestRetentionSelection(t *testing.T) {
	// A <- B <- C is one chain, D <- E another; created in that order.
	a := manifest("A", "", "2026-01-01T00:00:00Z", 0)
	b := manifest("B", "A", "2026-01-02T00:00:00Z", 1)
	snaps := []*backup.Manifest{
		manifest("C", "B", "2026-01-03T00:00:00Z", 2),
		a,
		manifest("E", "D", "2026-01-05T00:00:00Z", 1),
		b,
		manifest("D", "C", "2026-01-04T00:00:00Z", 0),
	}
	for keep, want := range map[int][]string{
		1: {"A", "B", "C"}, // E needs D
		2: {"A", "B", "C"},
		3: {}, // C needs B and A
		9: {},
	} {
		got, err := backupapp.RetentionSelection(snaps, keep)
		require.NoError(t, err)
		assert.Equal(t, want, got, "keep=%d", keep)
	}

	// Kit writes portable snapshots with depth zero. Use a nonzero depth
	// here to isolate the metadata stop from the baseline stop.
	portable := manifest("P", "A", "2026-01-02T00:00:00Z", 3)
	portable.Metadata = &backup.ManifestMetadata{Format: "x", Blob: "b"}
	got, err := backupapp.RetentionSelection([]*backup.Manifest{a, portable}, 1)
	require.NoError(t, err)
	assert.Equal(t, []string{"A"}, got)

	_, err = backupapp.RetentionSelection(nil, 0)
	require.ErrorContains(t, err, "keep must be at least 1")
	_, err = backupapp.RetentionSelection([]*backup.Manifest{b}, 1)
	require.ErrorContains(t, err, `snapshot B needs missing parent "A"`)
}
