package directorytest

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestMapViews(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	current, err := st.MapViewsContext(ctx)
	require.NoError(t, err)
	require.Equal(t, store.MapViews{Views: []store.MapView{}}, current)
	save := func(views ...store.MapView) {
		t.Helper()
		saved, err := st.SaveMapViewsContext(ctx, store.MapViews{Revision: current.Revision, Views: views})
		require.NoError(t, err)
		assert.Equal(t, current.Revision+1, saved.Revision)
		current, err = st.MapViewsContext(ctx)
		require.NoError(t, err)
		require.Equal(t, saved, current)
	}
	fiji := store.MapView{Name: " Fiji ", Query: " friends ", West: 170, East: 190, South: -20, North: -14}
	save(fiji)
	fiji.ID, fiji.Name, fiji.Query = 1, "Fiji", "friends"
	require.Equal(t, []store.MapView{fiji}, current.Views)
	stale := current
	lisbon := store.MapView{Name: "Lisbon", West: -10, East: -9, South: 38, North: 39}
	save(fiji, lisbon)
	lisbon.ID = 2
	_, err = st.SaveMapViewsContext(ctx, stale)
	require.ErrorIs(t, err, store.ErrMapViewsChanged)
	save(lisbon, fiji)
	assert.Equal(t, []store.MapView{lisbon, fiji}, current.Views)
	save(fiji)
	save(lisbon, fiji)
	assert.Equal(t, []store.MapView{lisbon, fiji}, current.Views)
	save(fiji)
	save(fiji, store.MapView{Name: "fiji", West: -180, East: 180, South: -90, North: 90})
	assert.Equal(t, current.Revision, current.Views[1].ID)
	assert.Greater(t, current.Views[1].ID, lisbon.ID)
	save([]store.MapView{}...)
	assert.NotNil(t, current.Views)
	assert.Empty(t, current.Views)
}

func TestMapViewsLimits(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	v := store.MapView{Name: strings.Repeat("é", 60), Query: strings.Repeat("🌐", 200), West: 180, East: 190, South: -90, North: 90}
	saved, err := st.SaveMapViewsContext(ctx, store.MapViews{Views: []store.MapView{v}})
	require.NoError(t, err)
	for name, edit := range map[string]func(*store.MapView){
		"blank":        func(v *store.MapView) { v.Name = "  " },
		"long name":    func(v *store.MapView) { v.Name += "a" },
		"long filter":  func(v *store.MapView) { v.Query += "a" },
		"negative ID":  func(v *store.MapView) { v.ID = -1 },
		"future ID":    func(v *store.MapView) { v.ID = 2 },
		"west low":     func(v *store.MapView) { v.West = -181 },
		"west high":    func(v *store.MapView) { v.West = 181 },
		"empty width":  func(v *store.MapView) { v.East = v.West },
		"south":        func(v *store.MapView) { v.South = -91 },
		"north":        func(v *store.MapView) { v.North = 91 },
		"empty height": func(v *store.MapView) { v.South = v.North },
	} {
		t.Run(name, func(t *testing.T) {
			bad := v
			edit(&bad)
			_, err := st.SaveMapViewsContext(t.Context(), store.MapViews{Revision: saved.Revision, Views: []store.MapView{bad}})
			require.ErrorAs(t, err, new(store.InvalidMapViewsError))
		})
	}
	other := v
	other.Name = "Other"
	for _, views := range [][]store.MapView{nil, {v, other}, {saved.Views[0], v}} {
		_, err := st.SaveMapViewsContext(ctx, store.MapViews{Revision: saved.Revision, Views: views})
		require.ErrorAs(t, err, new(store.InvalidMapViewsError))
	}
	other.ID = 1
	_, err = st.SaveMapViewsContext(ctx, store.MapViews{Revision: 1, Views: []store.MapView{saved.Views[0], other}})
	require.ErrorAs(t, err, new(store.InvalidMapViewsError))
	for i := 1; i < 100; i++ {
		saved.Views = append(saved.Views, store.MapView{Name: strconv.Itoa(i), East: 1, North: 1})
		saved, err = st.SaveMapViewsContext(ctx, saved)
		require.NoError(t, err)
	}
	require.Len(t, saved.Views, 100)
	saved.Views = append(saved.Views, store.MapView{Name: "Extra", East: 1, North: 1})
	_, err = st.SaveMapViewsContext(ctx, saved)
	require.EqualError(t, err, "You can keep at most 100 views. Delete one first.")
}
