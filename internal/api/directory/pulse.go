package directory

import (
	"context"
	"errors"
	"net/http"
	"time"

	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/calendarwindow"
	"go.kenn.io/msgvault/internal/store"
)

type PulseStore interface {
	PulseActivityContext(ctx context.Context, now time.Time) ([]store.PulseActivityDay, int, error)
	DirectoryPeoplePageContext(ctx context.Context, query store.DirectoryPeopleQuery) (*store.DirectoryPeoplePage, error)
	UpcomingPersonDatesContext(ctx context.Context, now time.Time) ([]store.UpcomingPersonDate, error)
}

type PulseResponse struct {
	Activity         []store.PulseActivityDay       `json:"activity,omitzero" doc:"Left out when the calendar is too large to read."`
	Streak           int                            `json:"streak"`
	Stale            bool                           `json:"stale" doc:"A stored contact date used for the overdue count or list may be out of date."`
	Today            string                         `json:"today"`
	Timezone         string                         `json:"timezone"`
	Dates            []store.UpcomingPersonDate     `json:"dates"`
	People           []store.DirectoryPersonSummary `json:"people"`
	PeopleNextCursor string                         `json:"people_next_cursor,omitempty"`
	CadenceCoverage  store.DirectoryCadenceCoverage `json:"cadence_coverage"`
}

func (s *Handler) handlePulse(w http.ResponseWriter, r *http.Request) {
	pulse, ok := s.Store.(PulseStore)
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "pulse_unavailable", "Pulse is unavailable")
		return
	}
	now, err := s.ActivityNow()
	if err != nil {
		s.writePersonError(w, err)
		return
	}
	upcoming, err := pulse.UpcomingPersonDatesContext(r.Context(), now)
	if err != nil {
		s.WriteDirectoryPeopleError(w, err)
		return
	}
	page, err := pulse.DirectoryPeoplePageContext(r.Context(), store.DirectoryPeopleQuery{
		UseStaleCadence: true, Cursor: r.URL.Query().Get("people_cursor"),
		Cadence: "overdue", Sort: store.DirectoryPeopleSortMostOverdue,
	})
	if err != nil {
		s.WriteDirectoryPeopleError(w, err)
		return
	}
	// A calendar too large to expand costs activity and the streak, not the page.
	activity, streak, err := pulse.PulseActivityContext(r.Context(), now)
	if err != nil && !errors.Is(err, calendarwindow.ErrQueryTooBroad) {
		s.WriteDirectoryPeopleError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, PulseResponse{
		Activity: activity, Streak: streak,
		Today: now.Format(time.DateOnly), Timezone: now.Location().String(), Dates: upcoming,
		People: page.People, PeopleNextCursor: page.NextCursor,
		CadenceCoverage: *page.CadenceCoverage, Stale: page.CadenceCoverage.Stale,
	})
}
