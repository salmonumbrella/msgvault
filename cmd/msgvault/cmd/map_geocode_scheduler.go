package cmd

import (
	"context"
	"time"

	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/geocode"
	"go.kenn.io/msgvault/internal/scheduler"
	"go.kenn.io/msgvault/internal/scheduler/daemonjobs"
	"go.kenn.io/msgvault/internal/store"
)

func registerMapGeocodeJob(sched *scheduler.Scheduler, gate api.LabeledOperationGate, st *store.Store, cfg config.MapConfig) error {
	writes := daemonjobs.Label(gate, "map geocoding")
	lookup := geocode.NewLookup(cfg.GeocoderURL, msgvaultUserAgent())
	return sched.AddJob(scheduler.Job{
		Name: "map-geocode", Interval: 10 * time.Minute,
		Run: func(ctx context.Context) error { return lookup.Run(ctx, st, writes.BeginWorkContext) },
	})
}
