package backupcmd

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScheduledRapidBackups(t *testing.T) {
	job, _, create := scheduledRepo(t)
	now := time.Now().UTC().Truncate(time.Second)
	job.Now = func() time.Time { return now }
	for range 3 {
		job.Requested.Store(true)
		require.NoError(t, job.Run(t.Context()))
	}
	job.Create = func(context.Context, string) (string, error) { return "", errors.New("disk full") }
	job.Requested.Store(true)
	require.ErrorContains(t, job.Run(t.Context()), "disk full")
	out := job.Status("disk full")
	assert.Equal(t, "failed", out.State)
	assert.Equal(t, savedStatus(t, job).LastAttempt.At, out.AttemptedAt)
	// The next snapshot can still be ahead of the daemon's clock.
	_, err := create(t.Context(), "later")
	require.NoError(t, err)
	assert.Equal(t, "on_time", job.Status("disk full").State)
}

func damagedNewest(t *testing.T) (Scheduled, string) {
	t.Helper()
	job, repo, create := scheduledRepo(t)
	require.NoError(t, job.Run(t.Context()))
	_, err := create(t.Context(), "manual")
	require.NoError(t, err)
	damaged := damageRetentionPack(t, repo, 1)
	require.NoError(t, job.Run(t.Context()))
	out := job.Status("")
	require.Len(t, out.Snapshots, 2)
	require.NotEmpty(t, out.Error)
	assert.Equal(t, "failed", out.State)
	assert.Equal(t, "failed", out.Snapshots[0].Check)
	assert.Equal(t, "checked", out.Snapshots[1].Check)
	return job, damaged
}

func TestScheduledDamagedNewest(t *testing.T) {
	job, damaged := damagedNewest(t)
	require.NoError(t, os.Rename(damaged+".saved", damaged))
	require.NoError(t, job.Run(t.Context()))
	out := job.Status("")
	assert.Equal(t, "on_time", out.State)
	assert.Equal(t, "checked", out.Snapshots[0].Check)
}

func TestScheduledFailedCheckSurvivesAttempts(t *testing.T) {
	job, damaged := damagedNewest(t)
	create := job.Create
	job.Requested.Store(true)
	job.Create = func(context.Context, string) (string, error) { return "", errors.New("disk full") }
	require.ErrorContains(t, job.Run(t.Context()), "disk full")
	out := job.Status("disk full")
	assert.Equal(t, "failed", out.State)
	assert.Equal(t, savedStatus(t, job).LastAttempt.At, out.AttemptedAt)
	assert.Equal(t, "disk full", out.Error)
	assert.Equal(t, "failed", out.Snapshots[0].Check)
	require.NoError(t, os.Rename(damaged+".saved", damaged))
	job.Requested.Store(true)
	job.Create = create
	require.NoError(t, job.Run(t.Context()))
	out = job.Status("")
	assert.Equal(t, "on_time", out.State)
	assert.Equal(t, "failed", out.Snapshots[1].Check)
}

func TestScheduledRequest(t *testing.T) {
	for _, when := range []string{"waiting", "creating", "failing"} {
		t.Run(when, func(t *testing.T) {
			job, _, create := scheduledRepo(t)
			require.NoError(t, job.Run(t.Context()))
			assert.Equal(t, "scheduled", job.Status("").Snapshots[0].Tag)
			_, err := create(t.Context(), "older")
			require.NoError(t, err)
			job.Keep = 1
			if when == "waiting" {
				begin := job.Begin
				job.Begin = func(ctx context.Context) (func(), bool) {
					job.Requested.Store(true)
					job.Begin = begin
					return begin(ctx)
				}
			} else {
				job.Requested.Store(true)
				job.Create = func(ctx context.Context, tag string) (string, error) {
					job.Requested.Store(true)
					job.Create = create
					if when == "failing" {
						return "", errors.New("disk full")
					}
					return create(ctx, tag)
				}
			}
			err = job.Run(t.Context())
			if when == "failing" {
				require.ErrorContains(t, err, "disk full")
			} else {
				require.NoError(t, err)
			}
			require.NoError(t, job.Run(t.Context()))
			require.NoError(t, job.Run(t.Context()))
			status := job.Status("")
			want := int64(3)
			if when == "creating" {
				// Retention can keep the previous manual snapshot as a map parent.
				require.NotEmpty(t, status.Snapshots)
				want = 4
			} else {
				require.Len(t, status.Snapshots, 1)
			}
			snap := status.Snapshots[0]
			assert.Equal(t, "manual", snap.Tag)
			assert.Equal(t, want, snap.Messages)
			assert.Equal(t, "checked", snap.Check)
		})
	}
}

func TestScheduledStatus(t *testing.T) {
	job, _, create := scheduledRepo(t)
	assert.Equal(t, "none", Scheduled{}.Status("").State)
	assert.Equal(t, "never_run", job.Status("").State)
	require.NoError(t, job.Run(t.Context()))
	good := savedStatus(t, job)
	id, err := create(t.Context(), "second")
	require.NoError(t, err)
	now := job.Now()
	for _, tc := range []struct {
		name, state, check string
	}{
		{"missing", "on_time", "not_checked"},
		{"another repo", "on_time", "not_checked"},
		{"unreadable", "unknown", "not_checked"},
		{"failed check", "failed", "failed"},
		{"verified on retry", "on_time", "checked"},
		{"save failed", "failed", "not_checked"},
		{"interrupted", "failed", "not_checked"},
		{"newer snapshot", "on_time", "not_checked"},
		{"prune", "on_time", "checked"},
		{"no schedule", "unknown", "not_checked"},
		{"overdue", "overdue", "not_checked"},
		{"clock moved back", "on_time", "not_checked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := job
			b.StatusPath = t.TempDir() + "/status.json"
			status := good
			var jobError string
			status.LastAttempt = attempt{At: now, Error: "failure"}
			switch tc.name {
			case "missing":
			case "unreadable":
				require.NoError(t, os.WriteFile(b.StatusPath, []byte("{"), 0600))
			case "no schedule":
				b.Schedule = ""
			case "overdue":
				b.Now = func() time.Time { return now.AddDate(0, 0, 1) }
			case "clock moved back":
				b.Now = func() time.Time { return now.Add(-2 * time.Minute) }
			default:
				switch tc.name {
				case "another repo":
					status.Repo = t.TempDir()
				case "failed check", "verified on retry":
					status.LastAttempt.SnapshotID = id
					status.LastAttempt.At, err = time.Parse(time.RFC3339, job.Status("").Snapshots[1].CreatedAt)
					require.NoError(t, err)
					if tc.name == "verified on retry" {
						status.LastVerified.SnapshotID = id
					} else {
						status.FailedChecks = map[string]string{id: "pack missing"}
					}
				case "save failed", "newer snapshot":
					status.LastAttempt.At = now.Add(-2 * time.Minute)
					jobError = status.LastAttempt.Error
				case "prune":
					status.LastAttempt.SnapshotID = id
					status.LastVerified.SnapshotID = id
					status.LastAttempt.PruneFailed = true
					jobError = status.LastAttempt.Error
				}
				require.NoError(t, status.save(b.StatusPath))
			}
			if tc.name == "save failed" {
				run := b
				run.StatusPath = t.TempDir()
				run.Requested.Store(true)
				err := run.Run(t.Context())
				require.Error(t, err)
				jobError = err.Error()
			}
			out := b.Status(jobError)
			if tc.name == "save failed" {
				assert.Equal(t, jobError, out.Error)
			}
			assert.Equal(t, tc.state, out.State)
			assert.Equal(t, tc.name == "interrupted" || tc.name == "failed check", !out.AttemptedAt.IsZero())
			assert.Equal(t, tc.name == "prune", out.PruneFailed)
			assert.Equal(t, tc.state == "failed" || out.PruneFailed || tc.name == "unreadable", out.Error != "")
			require.Len(t, out.Snapshots, 2)
			assert.Equal(t, id, out.Snapshots[0].SnapshotID)
			assert.Equal(t, tc.check, out.Snapshots[0].Check)
			if tc.name == "failed check" {
				assert.Equal(t, status.LastAttempt.Error, out.Error)
			}
			if tc.name == "another repo" {
				assert.Equal(t, "not_checked", out.Snapshots[1].Check)
			}
		})
	}
}
