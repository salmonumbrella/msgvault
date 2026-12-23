package cmd

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
)

func TestPersonPaymentCommandDecodesStdinStrictly(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	var requests, bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(err)
		requests, bodies = append(requests, r.Method+" "+r.URL.Path), append(bodies, string(body))
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = w.Write([]byte(`{"id":9}`))
	}))
	t.Cleanup(srv.Close)
	ctx := withStoreResolverConfig(t, &config.Config{Remote: config.RemoteConfig{URL: srv.URL, AllowInsecure: true}})
	run := func(stdin string, args ...string) (string, error) {
		command := newPersonPaymentCommand()
		var out bytes.Buffer
		command.SetIn(strings.NewReader(stdin))
		command.SetOut(&out)
		command.SetErr(&out)
		command.SetArgs(args)
		command.SetContext(ctx)
		err := command.Execute()
		return out.String(), err
	}
	wire := `{"message_id":3,"instructions":{"method":"wire","wire":{"account":"` + cliPaymentSentinels[0] +
		`","iban":"` + cliPaymentSentinels[1] + `","swift_bic":"` + cliPaymentSentinels[2] + `"}}}`

	out, err := run(wire, "add", "7")
	require.NoError(err)
	assert.Equal("{\"id\":9}\n", out, "output ends with a newline")
	for _, step := range []struct{ stdin, verb string }{{"", "list"}, {wire, "edit"}, {"", "retire"}} {
		args := []string{step.verb, "7"}
		if step.verb != "list" {
			args = append(args, "3")
		}
		_, err = run(step.stdin, args...)
		require.NoError(err, step.verb)
	}
	require.Equal([]string{"POST /api/v1/people/7/payments", "GET /api/v1/people/7/payments",
		"PUT /api/v1/people/7/payments/3", "DELETE /api/v1/people/7/payments/3"}, requests)
	assert.JSONEq(wire, bodies[0])
	assert.JSONEq(wire, bodies[2])
	assert.Equal([]string{"", ""}, []string{bodies[1], bodies[3]}, "list and retire send no body")

	for name, stdin := range map[string]string{"unknown member": `{"` + cliPaymentSentinels[1] + `":1}`, "trailing value": wire + wire} {
		out, err := run(stdin, "add", "7")
		require.ErrorContains(err, "standard input must hold exactly one JSON payment object", name)
		assertNoCLIPaymentValues(t, out+err.Error())
	}
	_, err = run(wire+strings.Repeat(" ", 64<<10)+wire, "add", "7")
	require.ErrorContains(err, "standard input exceeds 64 KiB")
	assertNoCLIPaymentValues(t, err.Error())
	assert.Len(requests, 4, "refused input never reaches the daemon")
}
