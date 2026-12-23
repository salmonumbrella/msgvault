package emailtags

import (
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestValidateActionKey(t *testing.T) {
	for _, key := range []string{"", strings.Repeat("a", 129), "space key", "tab\t", "newline\n", "é", "\x7f"} {
		require.Error(t, ValidateActionKey(key))
	}
	for _, key := range []string{"key", strings.Repeat("a", 128), "!~"} {
		require.NoError(t, ValidateActionKey(key))
	}
}
