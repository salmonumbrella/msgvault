package personagenda

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/taskclient"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/katatest"
)

type integrationPeople map[int64][]string

func (p integrationPeople) ListPersonUIDsContext(_ context.Context, id int64) ([]string, error) {
	return append([]string(nil), p[id]...), nil
}

type editAfterRead struct{ TaskClient }

func (c editAfterRead) GetTask(ctx context.Context, project, taskID string) (taskclient.KataTask, error) {
	task, err := c.TaskClient.GetTask(ctx, project, taskID)
	if err != nil {
		return task, err
	}
	_, err = c.MutateMetadataKey(ctx, project, task.UID, "external.key", nil, "kept")
	return task, err
}

func TestPersonAgendaAgainstPinnedKataService(t *testing.T) {
	t.Parallel()
	native := katatest.NewHosted(t, "msgvault")
	server := httptest.NewTLSServer(native.Handler())
	t.Cleanup(server.Close)
	client, err := taskclient.ConnectKata(t.Context(), taskclient.IntegrationConfig{Enabled: true, Endpoint: server.URL, HTTPClient: server.Client(), DefaultProject: "msgvault"})
	require.NoError(t, err)
	people := integrationPeople{1: {"person-a", "retired-person-a"}, 2: {"person-b"}, 3: {"bounded", "retired-bounded"}, 4: {"empty-person"}}
	agenda := Service{Tasks: client, People: people, Project: "msgvault"}

	const shared = "urn:uuid:77822e26-3cd5-40d0-a0fd-6f0ff63b204b"
	names := []string{"Alice Example", "Bob Example"}
	cardAgenda := func(t *testing.T, bobRemoteUID string) (Service, [2]int64) {
		t.Helper()
		st := testutil.NewTestStore(t)
		_, books, err := st.ReplaceCardDAVDiscoveryContext(t.Context(), store.CardDAVDiscoveryInput{
			ConnectionName: "personal", BaseURL: "https://contacts.example.test/dav", Username: "example",
			PrincipalURL: "https://contacts.example.test/principal/",
			HomeURL:      "https://contacts.example.test/books/",
			Books: []store.CardDAVDiscoveredBook{
				{CanonicalURL: "https://contacts.example.test/books/one/", DisplayName: "One"},
				{CanonicalURL: "https://contacts.example.test/books/two/", DisplayName: "Two"},
			},
		})
		require.NoError(t, err)
		require.Len(t, books, 2)
		ctx := t.Context()
		var ids [2]int64
		for i, uid := range []string{shared, "bob-uid"} {
			remoteUID := shared
			if i == 1 {
				remoteUID = bobRemoteUID
			}
			require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind(`INSERT INTO persons
				(vcard_uid, display_name) VALUES (?, ?) RETURNING id`), uid, names[i]).Scan(&ids[i]))
			body := []byte("BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + remoteUID + "\r\nFN:" + names[i] + "\r\nEND:VCARD\r\n")
			_, err := st.DB().ExecContext(ctx, st.Rebind(`INSERT INTO carddav_resources (
				address_book_id, href, remote_uid, remote_etag, remote_body,
				remote_semantic_hash, local_hash, mapping_status, governance, person_id
			) VALUES (?, ?, ?, 'etag', ?, 'hash', 'local', 'mapped', 'remote', ?)`),
				books[i].ID, books[i].CanonicalURL+"person.vcf", remoteUID, body, ids[i])
			require.NoError(t, err)
		}
		return Service{Tasks: client, People: st, Project: "msgvault"}, ids
	}

	t.Run("CardDAV-only UID names nobody", func(t *testing.T) {
		service, _ := cardAgenda(t, "remote-only")
		others, err := service.otherPeople(t.Context(), map[string]any{PersonMetadataKey: "remote-only"}, []string{shared})
		require.NoError(t, err)
		assert.Empty(t, others)
	})

	t.Run("shared card UID in two address books", func(t *testing.T) {
		ctx := t.Context()
		service, ids := cardAgenda(t, shared)
		task, err := service.Create(ctx, ids[0], "shared-card", CreateInput{Title: "Prepare notes"})
		require.NoError(t, err)
		_, err = service.Link(ctx, ids[1], task.Ref, "")
		require.NoError(t, err)
		for i, id := range ids {
			result, err := service.List(ctx, id)
			require.NoError(t, err)
			require.Len(t, result.Items, 1)
			assert.Equal(t, []string{names[1-i]}, result.Items[0].OtherPeople)
		}
	})

	t.Run("same todo for different people", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		input := CreateInput{Title: "Review the project proposal", Body: "Read the attached proposal and send comments."}
		first, err := agenda.Create(t.Context(), 1, "same-todo-person-a", input)
		require.NoError(err)
		second, err := agenda.Create(t.Context(), 2, "same-todo-person-b", input)
		require.NoError(err)
		assert.NotEqual(first.UID, second.UID)
		retried, err := agenda.Create(t.Context(), 2, "same-todo-person-b", input)
		require.NoError(err)
		assert.Equal(second.UID, retried.UID)
		_, err = agenda.Unlink(t.Context(), 1, first.UID)
		require.NoError(err)
		_, err = agenda.Unlink(t.Context(), 2, second.UID)
		require.NoError(err)
	})

	t.Run("shared task and virtual list", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		input := CreateInput{Title: "Prepare notes", Body: "Synthetic context", PriorityValue: new(int64(1)), Labels: []string{"agenda"}}
		created, err := agenda.Create(t.Context(), 1, "stable-create-key", input)
		require.NoError(err)
		assert.NotEmpty(created.UID)
		assert.Equal("agenda", created.List)
		assert.Equal("Synthetic context", created.Body)
		assert.Equal(int64(1), *created.PriorityValue)
		retried, err := agenda.Create(t.Context(), 1, "stable-create-key", input)
		require.NoError(err)
		assert.Equal(created.UID, retried.UID)

		_, err = client.MutateMetadataKey(t.Context(), "msgvault", created.UID, "msgvault.person.note", nil, "from calendar")
		require.NoError(err)
		_, err = agenda.Link(t.Context(), 2, created.Ref, "")
		require.NoError(err)
		for id, other := range map[int64]string{1: "person-b", 2: "person-a"} {
			listed, err := agenda.List(t.Context(), id)
			require.NoError(err)
			require.Len(listed.Items, 1)
			assert.Equal(created.UID, listed.Items[0].UID)
			assert.Equal([]string{other}, listed.Items[0].OtherPeople)
		}
		direct, err := client.GetTask(t.Context(), "msgvault", created.UID)
		require.NoError(err)
		assert.Equal("person-a", direct.Metadata[PersonMetadataKey])
		assert.Equal("agenda", direct.Metadata[ListMetadataKey])

		_, err = client.MutateMetadataKey(t.Context(), "msgvault", created.UID, "external.key", nil, "kept")
		require.NoError(err)
		moved, err := agenda.Update(t.Context(), 2, created.UID, UpdateInput{List: new("Gift ideas")})
		require.NoError(err)
		assert.Equal("gift ideas", moved.List)
		_, err = agenda.Update(t.Context(), 3, created.UID, UpdateInput{List: new("work")})
		require.ErrorIs(err, taskclient.ErrNotFound)
		_, err = agenda.Unlink(t.Context(), 3, created.UID)
		require.NoError(err)
		direct, err = client.GetTask(t.Context(), "msgvault", created.UID)
		require.NoError(err)
		assert.Equal("person-a", direct.Metadata[PersonMetadataKey])

		_, err = agenda.Unlink(t.Context(), 1, created.UID)
		require.NoError(err)
		direct, err = client.GetTask(t.Context(), "msgvault", created.UID)
		require.NoError(err)
		assert.NotContains(direct.Metadata, PersonMetadataKey)
		assert.Equal("person-b", direct.Metadata["msgvault.person.person-b"])
		assert.Equal("kept", direct.Metadata["external.key"])
		assert.Equal("gift ideas", direct.Metadata[ListMetadataKey])
		assert.Equal("from calendar", direct.Metadata["msgvault.person.note"])
		linked, err := agenda.Link(t.Context(), 2, created.UID, "")
		require.NoError(err)
		assert.Equal(direct.Revision, linked.Revision)
	})

	t.Run("aliases and server filtering", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		alias, err := client.CreateTask(t.Context(), "msgvault", "alias", taskclient.KataCreate{Title: "Alias task", Metadata: map[string]any{PersonMetadataKey: "retired-person-a", "msgvault.person.person-a": "person-a", "waiting.for": "someone"}})
		require.NoError(err)
		linked, err := agenda.Link(t.Context(), 1, alias.UID, "")
		require.NoError(err)
		assert.Equal(alias.Revision, linked.Revision)
		for i := range 5 {
			_, err := client.CreateTask(t.Context(), "msgvault", fmt.Sprintf("unrelated-%d", i), taskclient.KataCreate{Title: []string{"Buy a desk", "Schedule lunch", "Renew parking", "Plant tomatoes", "Return package"}[i], Body: strings.Repeat("x", 256*1024), Metadata: map[string]any{PersonMetadataKey: "unrelated-person"}})
			require.NoError(err)
		}
		_, err = client.CreateTask(t.Context(), "msgvault", "malformed-unrelated", taskclient.KataCreate{Title: "Malformed unrelated task", Metadata: map[string]any{PersonMetadataKey: []string{"other-person"}, ListMetadataKey: 7}})
		require.NoError(err)
		closed, err := agenda.Create(t.Context(), 1, "closed", CreateInput{Title: "Cancelled task"})
		require.NoError(err)
		native.Endpoint(server).CloseIssue(t, closed.UID)

		listed, err := agenda.List(t.Context(), 1)
		require.NoError(err)
		require.Len(listed.Items, 1)
		assert.Equal(alias.UID, listed.Items[0].UID)
		assert.Equal("msgvault#"+alias.Ref, listed.Items[0].QualifiedRef)
		assert.Equal(StateOpen, listed.Items[0].State)
		assert.Equal("person-a", listed.PersonUID)
		assert.Equal([]string{"person-a", "retired-person-a"}, listed.PersonUIDs)
		assert.False(listed.Truncated)
		unlinker := agenda
		unlinker.Tasks = editAfterRead{client}
		_, err = unlinker.Unlink(t.Context(), 1, alias.UID)
		require.NoError(err)
		direct, err := client.GetTask(t.Context(), "msgvault", alias.UID)
		require.NoError(err)
		assert.NotContains(direct.Metadata, PersonMetadataKey)
		assert.NotContains(direct.Metadata, "msgvault.person.person-a")
		assert.Equal("someone", direct.Metadata["waiting.for"])
		assert.Equal("kept", direct.Metadata["external.key"])
	})

	t.Run("malformed owned metadata is not overwritten", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		for i, metadata := range []map[string]any{
			{PersonMetadataKey: []string{"person-a"}},
			{PersonMetadataKey: ""},
			{PersonMetadataKey: 7},
			{PersonMetadataKey: "person-a", AdditionalPersonKey("person-b"): 7},
			{PersonMetadataKey: "person-a", AdditionalPersonKey("person-b"): "bounded"},
			{PersonMetadataKey: "person-a", ListMetadataKey: 7},
			{PersonMetadataKey: "person-a", ListMetadataKey: strings.Repeat("x", 81)},
		} {
			task, err := client.CreateTask(t.Context(), "msgvault", fmt.Sprintf("malformed-%d", i), taskclient.KataCreate{Title: fmt.Sprintf("Malformed owned metadata %d", i), Metadata: metadata})
			require.NoError(err)
			want := ErrUnsafePersonMetadata
			if i >= 5 {
				want = ErrUnsafeListMetadata
			}
			personID := int64(1)
			if _, ok := metadata[AdditionalPersonKey("person-b")]; ok {
				personID = 2
				listed, err := agenda.List(t.Context(), 1)
				require.NoError(err)
				assert.True(slices.ContainsFunc(listed.Items, func(item Item) bool { return item.UID == task.UID }))
			}
			_, err = agenda.Link(t.Context(), personID, task.UID, "work")
			require.ErrorIs(err, want)
			_, err = agenda.Unlink(t.Context(), personID, task.UID)
			require.ErrorIs(err, want)
			_, err = agenda.Update(t.Context(), personID, task.UID, UpdateInput{List: new("work")})
			require.ErrorIs(err, want)
			after, err := client.GetTask(t.Context(), "msgvault", task.UID)
			require.NoError(err)
			assert.Equal(task.Revision, after.Revision)
			assert.Equal(task.Metadata, after.Metadata)

			if personID == 2 {
				_, err = agenda.Update(t.Context(), 1, task.UID, UpdateInput{List: new("work")})
				require.NoError(err)
				_, err = agenda.Unlink(t.Context(), 1, task.UID)
				require.NoError(err)
				after, err = client.GetTask(t.Context(), "msgvault", task.UID)
				require.NoError(err)
				assert.NotContains(after.Metadata, PersonMetadataKey)
				assert.Equal("work", after.Metadata[ListMetadataKey])
				key := AdditionalPersonKey("person-b")
				assert.Equal(task.Metadata[key], after.Metadata[key])
			}
		}
	})

	t.Run("conditional writes preserve unrelated changes", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		task, err := client.CreateTask(t.Context(), "msgvault", "guards", taskclient.KataCreate{Title: "Guarded link"})
		require.NoError(err)
		_, err = client.MutateMetadataKey(t.Context(), "msgvault", task.UID, "external", nil, "kept")
		require.NoError(err)
		_, err = client.MutateMetadata(t.Context(), "msgvault", task.UID, task.Revision, map[string]any{PersonMetadataKey: "person-a", ListMetadataKey: "work"})
		require.ErrorIs(err, taskclient.ErrConflict)
		linked, err := client.MutateMetadataKey(t.Context(), "msgvault", task.UID, PersonMetadataKey, nil, "person-b")
		require.NoError(err)
		assert.Equal("kept", linked.Metadata["external"])
		assert.NotContains(linked.Metadata, ListMetadataKey)
		_, err = client.MutateMetadataKey(t.Context(), "msgvault", task.UID, PersonMetadataKey, nil, "person-a")
		require.ErrorIs(err, taskclient.ErrConflict)
		_, err = client.MutateMetadataKey(t.Context(), "msgvault", task.UID, PersonMetadataKey, "person-a", nil)
		require.ErrorIs(err, taskclient.ErrConflict)
		after, err := client.GetTask(t.Context(), "msgvault", task.UID)
		require.NoError(err)
		assert.Equal("person-b", after.Metadata[PersonMetadataKey])
	})

	t.Run("bounded across canonical and retired UID", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		for i := range 101 {
			uid := "bounded"
			if i >= 60 {
				uid = "retired-bounded"
			}
			_, err := client.CreateTask(t.Context(), "msgvault", fmt.Sprintf("bounded-%d", i), taskclient.KataCreate{Title: fmt.Sprintf("Task %03d", i), Metadata: map[string]any{PersonMetadataKey: uid}})
			require.NoError(err)
		}
		listed, err := agenda.List(t.Context(), 3)
		require.NoError(err)
		assert.Len(listed.Items, 100)
		assert.True(listed.Truncated)
		assert.Equal([]string{"bounded", "retired-bounded"}, listed.PersonUIDs)
		empty, err := agenda.List(t.Context(), 4)
		require.NoError(err)
		assert.NotNil(empty.Items)
		assert.Empty(empty.Items)
		assert.False(empty.Truncated)
	})
}

func (p integrationPeople) ResolvePersonByVCardUIDContext(ctx context.Context, uid string) (*store.Person, error) {
	for id, uids := range p {
		if uids[0] == uid {
			return p.GetPersonContext(ctx, id)
		}
	}
	return nil, store.ErrPersonNotFound
}

func (p integrationPeople) ResolveRetiredPersonUIDContext(_ context.Context, uid string) (*store.PersonUIDAlias, error) {
	for id, uids := range p {
		if slices.Contains(uids[1:], uid) {
			return &store.PersonUIDAlias{SurvivingPersonID: &id}, nil
		}
	}
	return nil, store.ErrPersonUIDAliasNotFound
}

func (p integrationPeople) GetPersonContext(_ context.Context, id int64) (*store.Person, error) {
	return &store.Person{ID: id, DisplayName: &p[id][0]}, nil
}
