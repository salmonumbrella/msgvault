package store

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"time"
)

// UpcomingPersonDate is the next yearly occurrence of a saved date.
type UpcomingPersonDate struct {
	PersonID    int64          `json:"person_id"`
	DisplayName *string        `json:"display_name,omitzero" nullable:"false"`
	DateKind    PersonDateKind `json:"date_kind"`
	Label       *string        `json:"label,omitzero" nullable:"false"`
	On          string         `json:"on"`
	DaysUntil   int            `json:"days_until"`
	Years       *int           `json:"years,omitzero" nullable:"false"`
}

// A current date of death from a declared source counts even if it is text only.
func confirmedDeathExistsSQL(personID string) string {
	return `EXISTS (SELECT 1 FROM person_dates death
		WHERE death.person_id = ` + personID + ` AND death.date_kind = 'death'
		  AND death.source IN (` + declaredProvenancesSQL() + `)
		  AND death.active_until IS NULL AND death.superseded_at IS NULL)`
}

// UpcomingPersonDatesContext lists dates from today through 14 days ahead.
func (s *Store) UpcomingPersonDatesContext(ctx context.Context, now time.Time) ([]UpcomingPersonDate, error) {
	// Keep the local calendar components in UTC for arithmetic. Local midnight
	// can be missing and a local day need not be 24 hours long.
	y, m, d := now.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	// Only January can fall in next year within the 14-day window.
	lastFebDay := time.Date(y, time.March, 0, 0, 0, 0, 0, time.UTC).Day()
	observedDay := "CASE WHEN d.date_month = 2 AND d.date_day > 28 THEN " + strconv.Itoa(lastFebDay) + " ELSE d.date_day END"
	// Group matching dates across profiles after a merge, keeping the year only if all known years agree.
	rows, err := s.db.QueryContext(ctx, `
		SELECT p.id, p.display_name, d.date_kind, NULLIF(d.label, ''),
		       CASE WHEN MIN(d.date_year) = MAX(d.date_year) THEN MAX(d.date_year) END,
		       d.date_month, `+observedDay+`
		FROM person_dates d JOIN persons p ON p.id = d.person_id
		WHERE d.active_until IS NULL AND d.superseded_at IS NULL
		 AND d.date_kind IN ('birthday', 'anniversary', 'custom')
		 AND (d.date_kind = 'custom' OR NOT `+confirmedDeathExistsSQL("p.id")+`)
		 AND d.date_month IS NOT NULL AND d.date_day IS NOT NULL
		 AND (d.calendar_scale IS NULL OR LOWER(d.calendar_scale) = 'gregorian')
		GROUP BY p.id, p.display_name, d.date_kind, NULLIF(d.label, ''), d.date_month, `+observedDay+`
		ORDER BY p.id, d.date_kind, NULLIF(d.label, '') NULLS LAST`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	dates := []UpcomingPersonDate{}
	for rows.Next() {
		var entry UpcomingPersonDate
		var date PartialDate
		if err := rows.Scan(&entry.PersonID, &entry.DisplayName, &entry.DateKind, &entry.Label, &date.Year, &date.Month, &date.Day); err != nil {
			return nil, err
		}
		on := time.Date(y, time.Month(*date.Month), *date.Day, 0, 0, 0, 0, time.UTC)
		if on.Before(today) {
			on = on.AddDate(1, 0, 0)
		}
		entry.DaysUntil = int(on.Sub(today) / (24 * time.Hour))
		if entry.DaysUntil > 14 {
			continue
		}
		entry.On = on.Format(time.DateOnly)
		if date.Year != nil && *date.Year <= on.Year() {
			entry.Years = new(on.Year() - *date.Year)
		}
		dates = append(dates, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortStableFunc(dates, func(a, b UpcomingPersonDate) int {
		if order := cmp.Compare(a.DaysUntil, b.DaysUntil); order != 0 {
			return order
		}
		if a.DisplayName == nil && b.DisplayName == nil {
			return 0
		}
		if a.DisplayName == nil {
			return 1
		}
		if b.DisplayName == nil {
			return -1
		}
		return cmp.Compare(directoryOrderKey(normalizeDirectoryText(*a.DisplayName)),
			directoryOrderKey(normalizeDirectoryText(*b.DisplayName)))
	})
	return dates, nil
}
