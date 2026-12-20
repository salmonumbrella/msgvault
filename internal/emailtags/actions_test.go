package emailtags

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProviderActionKeys(t *testing.T) {
	a, err := ActionKey("")
	require.NoError(t, err)
	b, err := ActionKey("")
	require.NoError(t, err)
	assert.NotEmpty(t, a)
	assert.NotEqual(t, a, b)
	key, err := ActionKey("   " + strings.Repeat("é", 64) + "   ")
	require.NoError(t, err)
	assert.Len(t, key, 128)
	for _, invalid := range []string{" \n ", "x\x00y", strings.Repeat("é", 65)} {
		_, err := ActionKey(invalid)
		require.Error(t, err)
	}
}

func TestProviderActionSameStep(t *testing.T) {
	a := Action{Kind: "tags", Provider: "gmail", Add: []string{"A", "B"}, Remove: []string{"C"}}
	b := a
	b.Add = []string{"B", "A"}
	assert.True(t, a.SameStep(b))
	b.Add = []string{"b", "A"}
	assert.False(t, a.SameStep(b))
	a.Provider, b.Provider = "msmail", "msmail"
	assert.True(t, a.SameStep(b))
	b.Remove = []string{"c"}
	assert.True(t, a.SameStep(b))
	b.Remove = []string{"other"}
	assert.False(t, a.SameStep(b))
	b.Remove = []string{"C", "extra"}
	assert.False(t, a.SameStep(b))
	b = a
	b.SourceID = 1
	assert.False(t, a.SameStep(b))
	b = a
	archived := true
	b.Kind, b.Add, b.Remove, b.Archived = "archive", nil, nil, &archived
	assert.False(t, a.SameStep(b))

	a = Action{Key: "step", Kind: "tags", MessageID: 12, SourceID: 8, Provider: "imap", ProviderMessageID: "Inbox|5", Account: "a@example.test", Mailbox: "Inbox", UIDValidity: 1, UID: 5, Add: []string{"A", "B"}}
	b = a
	b.Mailbox = "Other"
	assert.False(t, a.SameStep(b))
}
