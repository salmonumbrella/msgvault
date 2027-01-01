package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

const mapViewsKey = "map_views"

var ErrMapViewsChanged = errors.New("saved map views changed")

type InvalidMapViewsError string

func (e InvalidMapViewsError) Error() string { return string(e) }

type MapView struct {
	ID    int64   `json:"id" doc:"Use 0 for a new view, at most one per save. Send existing views, and a deleted view you put back, with their own ID."`
	Name  string  `json:"name"`
	Query string  `json:"query"`
	West  float64 `json:"west"`
	South float64 `json:"south"`
	East  float64 `json:"east" doc:"Greater than west. It passes 180 when the area crosses the 180° meridian, such as 190 for 170° west."`
	North float64 `json:"north"`
}

type MapViews struct {
	Revision int64     `json:"revision" doc:"Send the revision you last read. Each save adds 1."`
	Views    []MapView `json:"views" nullable:"false"`
}

func (s *Store) MapViewsContext(ctx context.Context) (MapViews, error) {
	views, _, err := s.readMapViews(ctx)
	return views, err
}

func (s *Store) readMapViews(ctx context.Context) (MapViews, string, error) {
	raw, found, err := s.GetArchiveMarker(ctx, mapViewsKey)
	if err != nil {
		return MapViews{}, "", err
	}
	if !found {
		return MapViews{Views: []MapView{}}, "", nil
	}
	var views MapViews
	if err := json.Unmarshal([]byte(raw), &views); err != nil {
		return MapViews{}, "", fmt.Errorf("read map views: %w", err)
	}
	return views, raw, nil
}

// SaveMapViewsContext replaces the ordered list only if it hasn't changed since the read.
func (s *Store) SaveMapViewsContext(ctx context.Context, next MapViews) (MapViews, error) {
	current, raw, err := s.readMapViews(ctx)
	if err != nil {
		return MapViews{}, err
	}
	if current.Revision != next.Revision {
		return MapViews{}, ErrMapViewsChanged
	}
	next.Views = slices.Clone(next.Views)
	if err := next.prepare(); err != nil {
		return MapViews{}, err
	}
	next.Revision++
	data, err := json.Marshal(next)
	if err != nil {
		return MapViews{}, err
	}
	var result sql.Result
	if raw == "" {
		result, err = s.db.ExecContext(ctx, s.Rebind("INSERT INTO archive_metadata (key, value) VALUES (?, ?) ON CONFLICT (key) DO NOTHING"), mapViewsKey, string(data))
	} else {
		result, err = s.db.ExecContext(ctx, s.Rebind("UPDATE archive_metadata SET value = ? WHERE key = ? AND value = ?"), string(data), mapViewsKey, raw)
	}
	if err != nil {
		return MapViews{}, fmt.Errorf("save map views: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return MapViews{}, err
	}
	if n == 0 {
		return MapViews{}, ErrMapViewsChanged
	}
	return next, nil
}

func (m MapViews) prepare() error {
	if m.Views == nil {
		return InvalidMapViewsError("Include the list of views.")
	}
	if len(m.Views) > 100 {
		return InvalidMapViewsError("You can keep at most 100 views. Delete one first.")
	}
	ids, names := map[int64]bool{}, map[string]bool{}
	for i := range m.Views {
		v := &m.Views[i]
		v.Name = strings.TrimSpace(v.Name)
		v.Query = strings.TrimSpace(v.Query)
		switch {
		case v.ID < 0 || v.ID > m.Revision:
			return InvalidMapViewsError("Use an existing view ID or zero for a new view.")
		case ids[v.ID] && v.ID == 0:
			return InvalidMapViewsError("Save one new view at a time.")
		case ids[v.ID]:
			return InvalidMapViewsError("Each view must have a different ID.")
		case v.Name == "":
			return InvalidMapViewsError("Give the view a name.")
		case utf8.RuneCountInString(v.Name) > 60:
			return InvalidMapViewsError("A name can have at most 60 characters.")
		case names[v.Name]:
			return InvalidMapViewsError("You already have a view named “" + v.Name + "”.")
		case utf8.RuneCountInString(v.Query) > 200:
			return InvalidMapViewsError("A filter can have at most 200 characters.")
		case !(-180 <= v.West && v.West <= 180 && v.West < v.East && !math.IsInf(v.East, 1)):
			return InvalidMapViewsError("West must be between −180 and 180 and less than east.")
		case !(-90 <= v.South && v.South < v.North && v.North <= 90):
			return InvalidMapViewsError("South and north must be between −90 and 90, with south less than north.")
		}
		ids[v.ID], names[v.Name] = true, true
		// At most one new view per revision, even when the newest view was deleted.
		if v.ID == 0 {
			v.ID = m.Revision + 1
		}
	}
	return nil
}
