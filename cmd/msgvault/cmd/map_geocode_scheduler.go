package cmd

import (
	"context"
	"time"

	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/geocode"
	"go.kenn.io/msgvault/internal/scheduler"
	"go.kenn.io/msgvault/internal/store"
)

func registerMapGeocodeJob(sched *scheduler.Scheduler, st *store.Store, cfg config.MapConfig) error {
	if cfg.GeocoderHost() == "" {
		return nil
	}
	lookup := geocode.NewLookup(cfg.GeocoderURL, msgvaultUserAgent())
	return sched.AddJob(scheduler.Job{
		Name: "map-geocode", Interval: 10 * time.Minute, Background: true, Preemptible: true, MaxRuntime: 30 * time.Second,
		Run: func(ctx context.Context) error { return lookup.Run(ctx, st) },
	})
}
