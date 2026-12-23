package cmd

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestPersonContactPointCommands(t *testing.T) {
	st := testutil.NewTestStore(t)
	person, err := st.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: "Alex Example"})
	require.NoError(t, err)
	srv := api.NewServer(&config.Config{}, &storeAPIAdapter{store: st}, nil, slog.New(slog.DiscardHandler))
	server := httptest.NewServer(srv.Router())
	t.Cleanup(server.Close)
	ctx := withStoreResolverConfig(t, &config.Config{Remote: config.RemoteConfig{URL: server.URL, AllowInsecure: true}})
	run := func(action string, args ...string) (string, error) {
		command := newPersonContactPointCommand()
		var out bytes.Buffer
		command.SetOut(&out)
		command.SetArgs(append([]string{action, strconv.FormatInt(person.ID, 10)}, args...))
		err := command.ExecuteContext(ctx)
		return out.String(), err
	}
	output, err := run("add", "--phone", "+12025550123:cell", "--email", "alex@example.org:work", "--address", "123 Example Street", "--json")
	require.NoError(t, err)
	var profile store.PersonProfile
	require.NoError(t, json.Unmarshal([]byte(output), &profile))
	require.Len(t, profile.ContactPoints, 2)
	require.Len(t, profile.Addresses, 1)
	_, err = run("add", "--phone", "+1 (202) 555-0123:work")
	require.ErrorContains(t, err, `phone "+1 (202) 555-0123" already saved`)
	_, err = run("add", "--email", "alex@example.org:home")
	require.ErrorContains(t, err, `email "alex@example.org" already saved`)
	_, err = run("add", "--phone", "+12025550124", "--address", "123 Example Street")
	require.ErrorContains(t, err, `address "123 Example Street" already saved`)
	_, err = run("remove", "--phone", "+12025550124")
	require.ErrorContains(t, err, `Current values: ["+12025550123"]`)
	_, err = run("remove", "--email", "alex@example.org", "--address", "Wrong Street")
	require.ErrorContains(t, err, "123 Example Street")
	after, err := st.GetPersonProfileContext(t.Context(), person.ID)
	require.NoError(t, err)
	assert.Equal(t, profile.Person.Revision, after.Person.Revision)
	output, err = run("remove", "--phone", "+1 (202) 555-0123", "--email", "alex@example.org", "--address", "123 Example Street")
	require.NoError(t, err)
	assert.Contains(t, output, "Removed phone +1 (202) 555-0123 from person")
	after, err = st.GetPersonProfileContext(t.Context(), person.ID)
	require.NoError(t, err)
	assert.Empty(t, after.ContactPoints)
	assert.Empty(t, after.Addresses)

	t.Run("ignore digits in phone type", func(t *testing.T) {
		_, err := run("add", "--phone", "+12025550123", "--phone", "+120255501232")
		require.NoError(t, err)
		_, err = run("remove", "--phone", "+12025550123:work2")
		require.NoError(t, err)
		after, err := st.GetPersonProfileContext(t.Context(), person.ID)
		require.NoError(t, err)
		require.Len(t, after.ContactPoints, 1)
		assert.Equal(t, "+120255501232", after.ContactPoints[0].OriginalValue)
	})

	t.Run("blank address prevents email removal", func(t *testing.T) {
		_, err := run("add", "--email", "alex@example.org")
		require.NoError(t, err)
		before, err := st.GetPersonProfileContext(t.Context(), person.ID)
		require.NoError(t, err)
		_, err = run("remove", "--email", "alex@example.org", "--address", " ")
		require.Error(t, err)
		after, err := st.GetPersonProfileContext(t.Context(), person.ID)
		require.NoError(t, err)
		assert.Equal(t, before.Person.Revision, after.Person.Revision)
		assert.Equal(t, before.ContactPoints, after.ContactPoints)
	})

	t.Run("ambiguous postal address", func(t *testing.T) {
		const street = "123 Example Street"
		for _, city := range []string{"Portland", "Salem"} {
			_, err := st.AddPersonAddressContext(t.Context(), person.ID, store.PersonAddressInput{
				AddressKind:   store.PersonAddressPostal,
				StreetAddress: new(street),
				Locality:      new(city),
				OriginalValue: street,
				Envelope:      store.ValueEnvelopeInput{Source: store.ProvenanceUser},
			})
			require.NoError(t, err)
		}
		before, err := st.GetPersonProfileContext(t.Context(), person.ID)
		require.NoError(t, err)
		require.Len(t, before.Addresses, 2)

		_, err = run("remove", "--address", street)
		require.ErrorContains(t, err, "Portland")
		require.ErrorContains(t, err, "Salem")
		after, err := st.GetPersonProfileContext(t.Context(), person.ID)
		require.NoError(t, err)
		assert.Equal(t, before.Person.Revision, after.Person.Revision)
		assert.Equal(t, before.Addresses, after.Addresses)
	})

	t.Run("repeated address is refused on add and promote", func(t *testing.T) {
		_, err := run("add", "--address", "Two", "--address", "Three")
		require.ErrorContains(t, err, "--address")
		err = newPersonPromoteCommand().ParseFlags([]string{"--address", "Two", "--address", "Three"})
		require.ErrorContains(t, err, "--address")
	})

	t.Run("repeated address prevents removal", func(t *testing.T) {
		_, err := run("add", "--address", "One")
		require.NoError(t, err)
		before, err := st.GetPersonProfileContext(t.Context(), person.ID)
		require.NoError(t, err)

		_, err = run("remove", "--address", "Missing", "--address", "One")
		require.ErrorContains(t, err, "--address")
		after, err := st.GetPersonProfileContext(t.Context(), person.ID)
		require.NoError(t, err)
		assert.Equal(t, before.Person.Revision, after.Person.Revision)
		assert.Equal(t, before.Addresses, after.Addresses)
	})
}
