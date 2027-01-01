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
			require.Len(t, status.Snapshots, 1)
			snap := status.Snapshots[0]
			assert.Equal(t, "manual", snap.Tag)
			assert.Equal(t, int64(3), snap.Messages)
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
		{"legacy", "on_time", "not_checked"},
		{"unreadable", "unknown", "not_checked"},
		{"failed check", "failed", "failed"},
		{"verified on retry", "on_time", "checked"},
		{"save failed", "failed", "not_checked"},
		{"interrupted", "failed", "not_checked"},
		{"newer snapshot", "on_time", "not_checked"},
		{"prune", "on_time", "checked"},
		{"no schedule", "unknown", "not_checked"},
		{"overdue", "overdue", "not_checked"},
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
			default:
				switch tc.name {
				case "another repo":
					status.Repo = t.TempDir()
				case "legacy":
					status.Repo = ""
				case "failed check", "verified on retry":
					status.LastAttempt.SnapshotID = id
					status.LastAttempt.CheckFailed = true
					status.LastAttempt.At, err = time.Parse(time.RFC3339, job.Status("").Snapshots[1].CreatedAt)
					require.NoError(t, err)
					if tc.name == "verified on retry" {
						status.LastVerified.SnapshotID = id
					}
				case "save failed", "newer snapshot":
					status.LastAttempt.At = now.Add(-2 * time.Minute)
					jobError = status.LastAttempt.Error
				case "prune":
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
			assert.Equal(t, tc.name == "failed check", out.CheckFailed)
			assert.Equal(t, tc.name == "prune", out.PruneFailed)
			assert.Equal(t, tc.state == "failed" || out.PruneFailed || tc.name == "unreadable", out.Error != "")
			require.Len(t, out.Snapshots, 2)
			assert.Equal(t, id, out.Snapshots[0].SnapshotID)
			assert.Equal(t, tc.check, out.Snapshots[0].Check)
			if tc.name == "failed check" {
				assert.Equal(t, "checked", out.Snapshots[1].Check)
			}
			if tc.name == "another repo" || tc.name == "legacy" {
				assert.Equal(t, "not_checked", out.Snapshots[1].Check)
			}
		})
	}
}
