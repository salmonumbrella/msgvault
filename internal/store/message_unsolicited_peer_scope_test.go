package store_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestTriageDomainBareHostError(t *testing.T) {
	f := storetest.New(t)
	for _, value := range []string{"https://example.test", "example.test/path", "owner@example.test", "example.test:80"} {
		_, err := f.Store.RecordTriageFeedbackContext(t.Context(), store.TriageFeedbackInput{Source: "human", Category: "unsolicited", IdentifierType: "domain", Identifier: value})
		require.ErrorIs(t, err, store.ErrInvalidTriageFeedback)
		require.ErrorContains(t, err, "bare domain")
	}
}
