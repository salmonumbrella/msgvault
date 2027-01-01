package directory

import (
	"context"
	"net/http"
	"time"

	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/store"
)

type PulseStore interface {
	UpcomingPersonDatesContext(ctx context.Context, now time.Time) ([]store.UpcomingPersonDate, error)
}

type PulseResponse struct {
	Today    string                     `json:"today"`
	Timezone string                     `json:"timezone"`
	Dates    []store.UpcomingPersonDate `json:"dates"`
}

func (s *Handler) handlePulse(w http.ResponseWriter, r *http.Request) {
	dates, ok := s.Store.(PulseStore)
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "pulse_unavailable", "Pulse is unavailable")
		return
	}
	cfg, ok := s.CurrentConfig()
	if !ok {
		cfg = s.Config
	}
	location := time.UTC
	if cfg != nil {
		var err error
		location, err = time.LoadLocation(cfg.Activity.Timezone)
		if err != nil {
			apiwire.WriteError(w, http.StatusServiceUnavailable, "pulse_timezone_invalid", "Invalid activity timezone")
			return
		}
	}
	now := s.ClockNow().In(location)
	upcoming, err := dates.UpcomingPersonDatesContext(r.Context(), now)
	if err != nil {
		s.writePersonError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, PulseResponse{Today: now.Format(time.DateOnly), Timezone: location.String(), Dates: upcoming})
}
