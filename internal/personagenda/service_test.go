package personagenda

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/taskclient"
)

type fakeIdentityStore struct {
	uids []string
	err  error
}

func (f fakeIdentityStore) ListPersonUIDsContext(_ context.Context, id int64) ([]string, error) {
	switch id {
	case 2:
		return []string{"current", "retired"}, nil
	case 3:
		return []string{"other"}, nil
	case 9:
		return []string{"unnamed"}, nil
	}
	return append([]string(nil), f.uids...), f.err
}

func TestPersonUIDFailureClassification(t *testing.T) {
	t.Parallel()
	lookupFailure := errors.New("identity store unavailable")
	for _, tt := range []struct {
		name    string
		store   fakeIdentityStore
		wantErr error
	}{
		{"no stable uid", fakeIdentityStore{}, ErrPersonIdentity},
		{"blank canonical uid", fakeIdentityStore{uids: []string{"   "}}, ErrPersonIdentity},
		{"lookup failure", fakeIdentityStore{err: lookupFailure}, ErrIdentityLookup},
	} {
		t.Run(tt.name, func(t *testing.T) {
			service := Service{Tasks: new(taskclient.KataClient), People: tt.store, Project: "msgvault"}
			_, err := service.List(t.Context(), 42)
			require.ErrorIs(t, err, tt.wantErr)
			if tt.store.err != nil {
				assert.ErrorIs(t, err, lookupFailure)
			}
		})
	}
}

func TestUpdateRejectsInvalidInputBeforeRemoteCall(t *testing.T) {
	t.Parallel()
	service := Service{Tasks: new(taskclient.KataClient), People: fakeIdentityStore{uids: []string{"canonical-uid"}}, Project: "msgvault"}
	for _, input := range []UpdateInput{{}, {List: new(strings.Repeat("x", 81))}, {List: new("bad\x00list")}} {
		_, err := service.Update(t.Context(), 42, "task", input)
		require.ErrorIs(t, err, taskclient.ErrRequestRejected)
	}
}

func TestItemKeepsOnlyHTTPWebURLs(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ raw, want string }{
		{"https://tasks.example/item/one", "https://tasks.example/item/one"},
		{"http://tasks.example/item/one", "http://tasks.example/item/one"},
		{"javascript:alert(1)", ""}, {"data:text/html,hello", ""}, {"//tasks.example/one", ""},
		{"/relative", ""}, {"https:opaque", ""},
	} {
		t.Run(tt.raw, func(t *testing.T) {
			item, err := itemFromTask(taskclient.KataTask{WebURL: tt.raw, Status: "closed"})
			require.NoError(t, err)
			assert.Equal(t, tt.want, item.WebURL)
			assert.Equal(t, StateCompleted, item.State)
		})
	}
}

func (f fakeIdentityStore) GetPersonByUIDContext(_ context.Context, uid string) (*store.Person, error) {
	switch uid {
	case "missing":
		return nil, store.ErrPersonNotFound
	case "ambiguous":
		return nil, store.ErrPersonUIDAmbiguous
	case "remote":
		return &store.Person{ID: 3}, nil
	case "unnamed":
		return &store.Person{ID: 9}, nil
	case "current", "retired":
		return &store.Person{ID: 2, DisplayName: new("Zoe")}, nil
	default:
		return nil, f.err
	}
}

func TestOtherPeople(t *testing.T) {
	lookupFailure := errors.New("identity store unavailable")
	s := Service{People: fakeIdentityStore{err: lookupFailure}}
	metadata := map[string]any{
		PersonMetadataKey:               "self",
		AdditionalPersonKey("invalid"):  7,
		AdditionalPersonKey("mismatch"): "failed",
	}
	for _, uid := range []string{"current", "retired", "unnamed", "missing", "ambiguous", "remote"} {
		metadata[AdditionalPersonKey(uid)] = uid
	}
	names, err := s.otherPeople(t.Context(), metadata, []string{"self"})
	require.NoError(t, err)
	assert.Equal(t, []string{"Person 9", "Zoe"}, names)
	metadata[AdditionalPersonKey("failed")] = "failed"
	_, err = s.otherPeople(t.Context(), metadata, []string{"self"})
	require.ErrorIs(t, err, ErrIdentityLookup)
	assert.ErrorIs(t, err, lookupFailure)
}
