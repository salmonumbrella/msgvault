package cmd

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPersonLookupCommand(t *testing.T) {
	t.Run("repeated address", func(t *testing.T) {
		requests, ctx := personDirectoryTestResponse(t, http.StatusOK, `{"matches":[]}`)
		cmd := newPersonLookupCommand()
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetArgs([]string{"--address", "alex@example.test", "--address", "blair@example.test"})
		require.ErrorContains(t, cmd.ExecuteContext(ctx), "--address")
		select {
		case r := <-requests:
			assert.Failf(t, "unexpected daemon request", "%s", r.URL)
		default:
		}
	})

	for _, tc := range []struct {
		name, payload, want string
		promote, checkJSON  bool
	}{
		{"saved", `{"matches":[{"person_id":3,"display_name":"Alex"}]}`, "3          -               Alex", false, true},
		{"participant", `{"matches":[{"participant_id":7}]}`, "-          7               -", true, false},
		{"ambiguous", `{"matches":[{"participant_id":7},{"participant_id":8}]}`, "-          7               -\n-          8               -", false, false},
		{"empty", `{"matches":[]}`, "No saved person or participant has this address.", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests, ctx := personDirectoryTestResponse(t, http.StatusOK, tc.payload)
			for _, asJSON := range []bool{false, true} {
				if asJSON && !tc.checkJSON {
					continue
				}
				cmd := newPersonLookupCommand()
				var output bytes.Buffer
				cmd.SetOut(&output)
				args := []string{"--address", "+12025550123"}
				if asJSON {
					args = append(args, "--json")
				}
				cmd.SetArgs(args)
				require.NoError(t, cmd.ExecuteContext(ctx))
				r := <-requests
				assert.Equal(t, "/api/v1/people/lookup", r.URL.Path)
				assert.Equal(t, "+12025550123", r.URL.Query().Get("address"))
				if asJSON {
					assert.JSONEq(t, tc.payload, output.String())
					continue
				}
				assert.Contains(t, output.String(), tc.want)
				if tc.promote {
					assert.Contains(t, output.String(), "Save with: msgvault person promote 7")
				} else {
					assert.NotContains(t, output.String(), "Save with:")
				}
			}
		})
	}

	t.Run("daemon error", func(t *testing.T) {
		_, ctx := personDirectoryTestResponse(t, http.StatusBadRequest, `{"error":"invalid_contact_lookup","message":"Invalid contact lookup parameters"}`)
		cmd := newPersonLookupCommand()
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetArgs([]string{"--address", "invalid"})
		require.ErrorContains(t, cmd.ExecuteContext(ctx), "+ or 00 followed by the country code")
	})
}
