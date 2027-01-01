package directory

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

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
