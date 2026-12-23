package store_test

import (
	"encoding/json/jsontext"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil"
	"testing"
)

func TestUpdateConversationMetadataKey(t *testing.T) {
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSourceContext(t.Context(), "subreddit", "example")
	require.NoError(t, err)
	id, err := st.EnsureConversationWithTypeContext(t.Context(), source.ID, "r/examplesub", "channel", "r/examplesub")
	require.NoError(t, err)
	change := func(raw jsontext.Value) (jsontext.Value, error) { return jsontext.Value(`"keep"`), nil }
	require.NoError(t, st.UpdateConversationMetadataKeyContext(t.Context(), id, "unrelated", change))
	require.NoError(t, st.UpdateConversationMetadataKeyContext(t.Context(), id, "subreddit", change))
	before, err := st.GetConversationMetadataContext(t.Context(), id)
	require.NoError(t, err)
	require.NoError(t, st.UpdateConversationMetadataKeyContext(t.Context(), id, "subreddit", func(raw jsontext.Value) (jsontext.Value, error) { return raw, nil }))
	after, err := st.GetConversationMetadataContext(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	assert.Contains(t, after.String, `"unrelated":"keep"`)
}
