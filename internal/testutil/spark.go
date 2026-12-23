package testutil

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

const sparkScript = `#!/bin/sh
echo "$*" >> "$CALLS"
case "$*" in
 "search --in me@example.test "*)
 if [ "$MODE" = refused ]; then echo '{"error":{"message":"access refused"}}'; exit 1; fi
 ;;
esac
case "$*" in
 "accounts --json")
 if [ "$MODE" = offline ]; then echo '{"error":{"message":"Desktop unavailable"}}'; exit 1; fi
 if [ "$NO_ALIAS" = 1 ]; then echo '{"accounts":[{"email":"me@example.test","aliases":null}]}'; exit 0; fi
 echo '{"accounts":[{"email":"me@example.test","aliases":[{"email":"alias@example.test"}],"teams":[{"shared_inboxes":[{"email":"team@example.test"}]}]}]}' ;;
 "search --in me@example.test --page-size 1 --json")
 echo '{}' ;;
 "search --in me@example.test --order ascending --page 1 --page-size 100 --json") echo "$FIRST" ;;
 "search --in me@example.test --order ascending --page 2 --page-size 100 --json")
 if [ "$MODE" = stopped ]; then echo '{"error":{"message":"page unavailable"}}'; exit 1; fi
 echo "$SECOND" ;;
 thread\ *\ --json) printf '%s' "$THREAD" ;;
 "attachment 44 --stream")
 if [ "$MODE" = partial ]; then printf broken; exit 1; fi
 printf complete ;;
 *) exit 22 ;;
esac
`

// FakeSpark installs a shell fixture driven by FIRST, SECOND and THREAD JSON.
func FakeSpark(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "spark"), []byte(sparkScript), 0700)) //nolint:gosec // The fake Spark CLI must be executable in the test directory.
	t.Setenv("PATH", bin)
	t.Setenv("CALLS", calls)
	t.Setenv("MODE", "")
	t.Setenv("NO_ALIAS", "")
	return calls
}
