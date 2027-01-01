package directory

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

type failingExportStore struct{}

func (failingExportStore) ExportPeopleVCardsContext(context.Context, []int64, func(store.PersonVCardExport) error) error {
	return errors.New("snapshot read failed")
}

func TestExportPeopleVCardsLogsFailure(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	h := Handler{Store: failingExportStore{}, Logger: slog.New(slog.NewTextHandler(&logs, nil))}
	rec := httptest.NewRecorder()
	h.handleExportPeopleVCards(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/people/vcards", nil))

	require.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Contains(t, rec.Body.String(), "Could not export people")
	assert.NotContains(t, rec.Body.String(), "snapshot read failed")
	assert.Contains(t, logs.String(), `error="snapshot read failed"`)
}

type exportWriter func([]byte) (int, error)

func (w exportWriter) Write(body []byte) (int, error) { return w(body) }

func TestExportPeopleVCardsInterrupted(t *testing.T) {
	t.Parallel()
	st := testutil.NewTestStore(t)
	for _, name := range []string{"Alex Example", "Bea Example"} {
		_, err := st.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: name})
		require.NoError(t, err)
	}
	for _, want := range []error{context.Canceled, io.ErrShortWrite} {
		ctx, cancel := context.WithCancel(t.Context())
		writes := 0
		counts, err := writePeopleVCards(ctx, st, nil, exportWriter(func(body []byte) (int, error) {
			writes++
			if writes == 2 {
				return 0, io.ErrShortWrite
			}
			if errors.Is(want, context.Canceled) {
				cancel()
			}
			return len(body), nil
		}))
		cancel()
		require.ErrorIs(t, err, want)
		assert.Equal(t, 1, counts.written)
	}
}

func TestExportPeopleVCardsSharedLookups(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	for _, email := range []string{"alex@example.com", "bea@example.com"} {
		id, err := st.EnsureParticipantContext(ctx, email, "", "example.com")
		require.NoError(t, err)
		// Per-person lookups would query email twice and phone once.
		if email == "alex@example.com" {
			_, err = st.DB().ExecContext(ctx, st.Rebind("UPDATE participants SET phone_number = ? WHERE id = ?"), "+12025550123", id)
			require.NoError(t, err)
		}
		_, _, err = st.CreatePersonFromParticipantContext(ctx, id)
		require.NoError(t, err)
	}
	standalone, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Casey Example"})
	require.NoError(t, err)
	logs := storetest.CaptureQueryLogs(t)
	counts, err := writePeopleVCards(ctx, st, []int64{standalone.ID}, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, 1, counts.written)
	assert.Zero(t, strings.Count(logs.String(), "SELECT binding.person_id, 'email'"))
	assert.Zero(t, strings.Count(logs.String(), "c.normalization NOT IN ("))

	logs.Reset()
	counts, err = writePeopleVCards(ctx, st, nil, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, 3, counts.written)
	assert.Equal(t, 1, strings.Count(logs.String(), "SELECT binding.person_id, 'email'"))
	assert.Equal(t, 2, strings.Count(logs.String(), "c.normalization NOT IN ("))
}

func TestExportPeopleVCardsConcurrentDeletion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "people.db")
	st := testutil.NewSQLiteTestStoreAt(t, path)
	writer, err := store.OpenForTest(ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, writer.Close()) })
	_, err = st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Alex Example"})
	require.NoError(t, err)
	b, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Bea Example"})
	require.NoError(t, err)
	counts, err := writePeopleVCards(ctx, st, nil, exportWriter(func(body []byte) (int, error) {
		if strings.Contains(string(body), "Alex Example") {
			require.NoError(t, writer.DeletePersonContext(ctx, b.ID, b.Revision))
		}
		return len(body), nil
	}))
	require.NoError(t, err)
	assert.Equal(t, 2, counts.written)
}
