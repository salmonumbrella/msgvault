package backupcmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/backup"
)

func scheduledRepo(t *testing.T) (Scheduled, *backup.Repo, func(context.Context, string) (string, error)) {
	t.Helper()
	repo, create := newRetentionRepo(t)
	// Ahead of the snapshots the test makes: a future one covers nothing.
	now := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
	schedule := fmt.Sprintf("0 %d * * *", (now.Local().Hour()+12)%24)
	return Scheduled{
		Repo: repo.Path(), Schedule: schedule, StatusPath: filepath.Join(t.TempDir(), "backup-status.json"), Version: "test",
		Now: func() time.Time { return now }, Logger: slog.New(slog.DiscardHandler),
		Begin:  func(context.Context) (func(), bool) { return func() {}, true },
		Create: create, Requested: new(atomic.Bool),
	}, repo, create
}

func savedStatus(t *testing.T, job Scheduled) backupStatus {
	t.Helper()
	status, err := job.readStatus()
	require.NoError(t, err)
	return status
}

func TestScheduledDue(t *testing.T) {
	local := time.Local
	time.Local = time.FixedZone("test", 2*60*60)
	t.Cleanup(func() { time.Local = local })
	latest := &backup.Manifest{SnapshotID: "manual", CreatedAt: "2026-01-01T00:00:00Z"}
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, schedule string
		latest         *backup.Manifest
		want           bool
	}{
		{"first", "0 4 * * *", nil, true},
		{"manual covers slot", "0 2 * * *", latest, false},
		{"changed schedule at local slot", "0 3 * * *", latest, true},
		{"no matching date", "0 3 31 2 *", latest, false},
		{"future snapshot", "0 2 * * *", &backup.Manifest{CreatedAt: "2026-02-01T00:00:00Z"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			due, err := (Scheduled{Schedule: tc.schedule}).due(tc.latest, now)
			require.NoError(t, err)
			assert.Equal(t, tc.want, due)
		})
	}
}

func TestScheduledChecksOwnSnapshotAndKeepsAll(t *testing.T) {
	job, repo, create := scheduledRepo(t)
	var id string
	job.Create = func(ctx context.Context, tag string) (string, error) {
		assert.Contains(t, savedStatus(t, job).LastAttempt.Error, "did not finish")
		var err error
		id, err = create(ctx, tag)
		require.NoError(t, err)
		_, err = create(ctx, "manual")
		require.NoError(t, err)
		damageRetentionPack(t, repo, 1)
		return id, nil
	}
	require.NoError(t, job.Run(t.Context()))
	status := savedStatus(t, job)
	assert.Equal(t, id, status.LastVerified.SnapshotID)
	assert.Equal(t, job.Now(), status.LastVerified.CheckedAt)
	assert.Empty(t, status.LastAttempt.Error)
	snapshots, err := repo.ListSnapshots()
	require.NoError(t, err)
	assert.Len(t, snapshots, 2)

	// The damaged manual snapshot doesn't hide the verified one before it.
	job.Create = func(context.Context, string) (string, error) { return "", errors.New("unexpected create") }
	var log bytes.Buffer
	job.Logger = slog.New(slog.NewTextHandler(&log, nil))
	require.NoError(t, job.Run(t.Context()))
	after := savedStatus(t, job)
	assert.Equal(t, status.LastVerified, after.LastVerified)
	assert.Equal(t, status.LastAttempt, after.LastAttempt)
	assert.NotEmpty(t, after.FailedChecks[snapshots[1].SnapshotID])
	assert.Contains(t, log.String(), "level=ERROR")
	assert.Contains(t, log.String(), "snapshot_id="+snapshots[1].SnapshotID)
	assert.Contains(t, log.String(), "problem=")

	// An unreadable parent covers nothing, so back up instead of failing on it.
	require.NoError(t, os.WriteFile(repo.Path("snapshots", id+".mvmanifest"), []byte("{"), 0600))
	require.ErrorContains(t, job.Run(t.Context()), "unexpected create")
}

func TestScheduledRetryAfterFailedCheck(t *testing.T) {
	job, repo, _ := scheduledRepo(t)
	require.NoError(t, job.Run(t.Context()))
	good := savedStatus(t, job).LastVerified
	require.NotEmpty(t, good.SnapshotID)
	restart := job
	job.Keep = 1
	tomorrow := job.Now().AddDate(0, 0, 1)
	job.Now = func() time.Time { return tomorrow }
	var damaged string
	job.Create = func(ctx context.Context, tag string) (string, error) {
		id, err := restart.Create(ctx, tag)
		require.NoError(t, err)
		damaged = damageRetentionPack(t, repo, 1)
		return id, nil
	}
	require.ErrorContains(t, job.Run(t.Context()), "checking snapshot")
	failed := savedStatus(t, job)
	assert.NotEmpty(t, failed.FailedChecks[failed.LastAttempt.SnapshotID])
	assert.Equal(t, good, failed.LastVerified)
	require.NotEmpty(t, failed.LastAttempt.SnapshotID)
	assert.Contains(t, failed.LastAttempt.Error, failed.LastAttempt.SnapshotID)
	restart.Keep = 1
	today := restart.Now
	restart.Now = job.Now // past the slot that the first snapshot covers
	retry := restart.Create
	restart.Create = func(context.Context, string) (string, error) {
		return "", errors.New("disk full")
	}
	require.ErrorContains(t, restart.Run(t.Context()), "disk full")
	status := savedStatus(t, job)
	assert.Equal(t, "disk full", status.LastAttempt.Error)
	assert.Equal(t, good, status.LastVerified)
	snapshots, err := repo.ListSnapshots()
	require.NoError(t, err)
	require.Len(t, snapshots, 2)
	require.ErrorContains(t, restart.Run(t.Context()), "disk full")
	require.NoError(t, os.Rename(damaged+".saved", damaged))
	restart.Now = today
	require.NoError(t, restart.Run(t.Context()))
	assert.Equal(t, failed.LastAttempt.SnapshotID, savedStatus(t, job).LastVerified.SnapshotID)
	restart.Now = job.Now
	restart.Create = retry
	require.NoError(t, restart.Run(t.Context()))
	snapshots, err = repo.ListSnapshots()
	require.NoError(t, err)
	require.Len(t, snapshots, 1)
	assert.NotEqual(t, failed.LastAttempt.SnapshotID, snapshots[0].SnapshotID)
	assert.Equal(t, snapshots[0].SnapshotID, savedStatus(t, job).LastVerified.SnapshotID)
}

func TestScheduledManualBackupDuringWait(t *testing.T) {
	job, repo, create := scheduledRepo(t)
	job.Keep = 1
	job.Create = func(context.Context, string) (string, error) { return "", errors.New("disk full") }
	require.ErrorContains(t, job.Run(t.Context()), "disk full")
	job.Begin = func(ctx context.Context) (func(), bool) {
		_, err := create(ctx, "older")
		require.NoError(t, err)
		_, err = create(ctx, "scheduled")
		require.NoError(t, err)
		return func() {}, true
	}
	job.Create = func(ctx context.Context, _ string) (string, error) { return create(ctx, "unexpected") }
	before := savedStatus(t, job)
	require.NoError(t, job.Run(t.Context()))
	status := savedStatus(t, job)
	assert.Equal(t, before.LastAttempt, status.LastAttempt)
	snapshots, err := repo.ListSnapshots()
	require.NoError(t, err)
	require.Len(t, snapshots, 2)
	assert.Equal(t, snapshots[1].SnapshotID, status.LastVerified.SnapshotID)
}

func TestScheduledTwoMissedSlotsGiveOneBackup(t *testing.T) {
	job, repo, create := scheduledRepo(t)
	job.Now = time.Now
	id, err := create(t.Context(), "manual")
	require.NoError(t, err)
	// Kit stamps snapshots with the wall clock, so republish this one as old.
	old, err := repo.LoadManifest(id)
	require.NoError(t, err)
	old.CreatedAt = time.Now().UTC().AddDate(0, 0, -3).Format(time.RFC3339)
	_, err = repo.WriteManifest(old)
	require.NoError(t, err)
	require.NoError(t, os.Remove(repo.Path("snapshots", id+".mvmanifest")))

	for range 2 {
		require.NoError(t, job.Run(t.Context()))
		snapshots, err := repo.ListSnapshots()
		require.NoError(t, err)
		require.Len(t, snapshots, 2)
		assert.Equal(t, snapshots[1].SnapshotID, savedStatus(t, job).LastVerified.SnapshotID)
	}
}

func TestScheduledCheckUnavailable(t *testing.T) {
	for _, name := range []string{"locked before create", "canceled after create"} {
		t.Run(name, func(t *testing.T) {
			job, repo, create := scheduledRepo(t)
			var id string
			unexpected := func(context.Context, string) (string, error) { return "", errors.New("unexpected create") }
			if name == "locked before create" {
				var err error
				id, err = create(t.Context(), "manual")
				require.NoError(t, err)
				lock, err := repo.AcquireExclusiveLock("create", false)
				require.NoError(t, err)
				t.Cleanup(func() { assert.NoError(t, lock.Release()) })
				job.Create = unexpected
				require.ErrorContains(t, job.Run(t.Context()), "checking snapshot")
				require.NoError(t, lock.Release())
			} else {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				job.Create = func(ctx context.Context, tag string) (string, error) {
					var err error
					id, err = create(ctx, tag)
					cancel()
					return id, err
				}
				require.ErrorIs(t, job.Run(ctx), context.Canceled)
			}
			failed := savedStatus(t, job)
			assert.Empty(t, failed.FailedChecks)
			assert.Empty(t, failed.LastVerified.SnapshotID)
			assert.Contains(t, failed.LastAttempt.Error, "checking snapshot")

			job.Create = unexpected
			require.NoError(t, job.Run(t.Context()))
			status := savedStatus(t, job)
			assert.Equal(t, verified{SnapshotID: id, CheckedAt: job.Now()}, status.LastVerified)
			assert.Equal(t, failed.LastAttempt, status.LastAttempt)
		})
	}
}

func TestScheduledPruneLocked(t *testing.T) {
	job, repo, _ := scheduledRepo(t)
	job.Keep = 1
	now := job.Now
	calls := 0
	job.Now = func() time.Time {
		calls++
		if calls == 2 {
			lock, err := repo.AcquireExclusiveLock("create", false)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, lock.Release()) })
		}
		return now()
	}
	require.ErrorContains(t, job.Run(t.Context()), "pruning packs")
	status := savedStatus(t, job)
	require.NotEmpty(t, status.LastVerified.SnapshotID)
	assert.True(t, status.LastAttempt.PruneFailed)
	assert.Contains(t, status.LastAttempt.Error, "pruning packs")
	require.NoError(t, job.Run(t.Context()))
	assert.Equal(t, status, savedStatus(t, job))
}

func TestWriteCreateSummary(t *testing.T) {
	var out bytes.Buffer
	m := &backup.Manifest{SnapshotID: "abc", BytesAdded: 1024, DurationSeconds: 2}
	require.NoError(t, WriteCreateSummary(&out, m, true))
	assert.JSONEq(t, `{"snapshot_id":"abc"}`, out.String())
	id, err := ScannerResult(out.Bytes(), nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "abc", id)
	_, err = ScannerResult(nil, []byte(`log
{"error":{"message":"first"}}
{"error":{"message":"disk full"}}
log`), errors.New("exit"))
	require.EqualError(t, err, "disk full")

	out.Reset()
	require.NoError(t, WriteCreateSummary(&out, m, false))
	assert.Equal(t, "Created snapshot abc (parent: initial)\nPacks added: 0\nBytes added: 1.0K\nDuration: 2.0s\n", out.String())
}
