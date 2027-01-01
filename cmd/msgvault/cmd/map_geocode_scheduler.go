package cmd

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/geocode"
	"go.kenn.io/msgvault/internal/scheduler"
	"go.kenn.io/msgvault/internal/scheduler/daemonjobs"
	"go.kenn.io/msgvault/internal/store"
)

func registerMapGeocodeJob(sched *scheduler.Scheduler, gate api.LabeledOperationGate, st *store.Store, cfg config.MapConfig, logger *slog.Logger) error {
	writes := daemonjobs.Label(gate, "map geocoding")
	lookup := geocode.NewLookup(cfg.GeocoderURL, msgvaultUserAgent())
	return sched.AddJob(scheduler.Job{
		Name: "map-geocode", Interval: 10 * time.Minute,
		Run: func(ctx context.Context) error {
			err := lookup.Run(ctx, st, writes.BeginWorkContext)
			if err != nil && logger != nil && ctx.Err() == nil && !errors.Is(err, context.Canceled) {
				// Database errors can include the address itself.
				reason, ok := errors.AsType[geocode.SearchError](err)
				if !ok {
					reason = "could not process saved addresses"
				}
				logger.Warn("Map address lookup failed", "error", reason)
			}
			return err
		},
	})
}
