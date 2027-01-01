package backupcmd

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/backup"
	"go.kenn.io/msgvault/internal/scheduler"
)

func scheduledRepo(t *testing.T) (Scheduled, *backup.Repo, func(context.Context, string) (string, error)) {
	t.Helper()
	repo, create := newRetentionRepo(t)
	now := time.Now().UTC().Truncate(time.Second)
	return Scheduled{
		Repo: repo.Path(), Schedule: "0 3 * * *", StatusPath: filepath.Join(t.TempDir(), "backup-status.json"), Version: "test",
		Now: func() time.Time { return now }, Logger: slog.New(slog.DiscardHandler),
		Begin:  func(context.Context) (func(), bool) { return func() {}, true },
		Create: func(ctx context.Context) (string, error) { return create(ctx, "scheduled") },
	}, repo, create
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
	job.Create = func(ctx context.Context) (string, error) {
		assert.Contains(t, readStatus(job.StatusPath).LastAttempt.Error, "did not finish")
		var err error
		id, err = create(ctx, "scheduled")
		require.NoError(t, err)
		_, err = create(ctx, "manual")
		require.NoError(t, err)
		damageRetentionPack(t, repo, 1)
		return id, nil
	}
	require.NoError(t, job.Run(t.Context()))
	status := readStatus(job.StatusPath)
	assert.Equal(t, id, status.LastVerified.SnapshotID)
	assert.Equal(t, job.Now(), status.LastVerified.CheckedAt)
	assert.Empty(t, status.LastAttempt.Error)
	snapshots, err := repo.ListSnapshots()
	require.NoError(t, err)
	assert.Len(t, snapshots, 2)
	packs, err := filepath.Glob(repo.Path("packs", "*", "*"))
	require.NoError(t, err)
	assert.Len(t, packs, 2)

	// The damaged manual snapshot doesn't hide the verified one before it.
	job.Create = func(context.Context) (string, error) { return "", errors.New("unexpected create") }
	require.NoError(t, job.Run(t.Context()))
	assert.Equal(t, status, readStatus(job.StatusPath))

	// An unreadable parent covers nothing, so back up instead of failing on it.
	require.NoError(t, os.WriteFile(repo.Path("snapshots", id+".mvmanifest"), []byte("{"), 0600))
	require.ErrorContains(t, job.Run(t.Context()), "unexpected create")
}

func TestScheduledRetryAfterFailedCheck(t *testing.T) {
	job, repo, _ := scheduledRepo(t)
	require.NoError(t, job.Run(t.Context()))
	good := readStatus(job.StatusPath).LastVerified
	require.NotEmpty(t, good.SnapshotID)
	restart := job
	job.Keep = 1
	tomorrow := job.Now().AddDate(0, 0, 1)
	job.Now = func() time.Time { return tomorrow }
	var damaged string
	job.Create = func(ctx context.Context) (string, error) {
		id, err := restart.Create(ctx)
		require.NoError(t, err)
		damaged = damageRetentionPack(t, repo, 1)
		return id, nil
	}
	require.ErrorContains(t, job.Run(t.Context()), "checking snapshot")
	failed := readStatus(job.StatusPath)
	assert.Equal(t, good, failed.LastVerified)
	require.NotEmpty(t, failed.LastAttempt.SnapshotID)
	assert.Contains(t, failed.LastAttempt.Error, failed.LastAttempt.SnapshotID)
	restart.Keep = 1
	today := restart.Now
	restart.Now = job.Now // past the slot that the first snapshot covers
	retry := restart.Create
	restart.Create = func(context.Context) (string, error) {
		return ScannerResult(nil, []byte(`log
{"error":{"message":"first"}}
{"error":{"message":"disk full"}}
log`), errors.New("exit"))
	}
	require.ErrorContains(t, restart.Run(t.Context()), "disk full")
	status := readStatus(job.StatusPath)
	assert.Equal(t, "disk full", status.LastAttempt.Error)
	assert.Equal(t, good, status.LastVerified)
	snapshots, err := repo.ListSnapshots()
	require.NoError(t, err)
	require.Len(t, snapshots, 2)
	require.ErrorContains(t, restart.Run(t.Context()), "disk full")
	require.NoError(t, os.Rename(damaged+".saved", damaged))
	restart.Now = today
	require.NoError(t, restart.Run(t.Context()))
	assert.Equal(t, failed.LastAttempt.SnapshotID, readStatus(job.StatusPath).LastVerified.SnapshotID)
	restart.Now = job.Now
	restart.Create = retry
	require.NoError(t, restart.Run(t.Context()))
	snapshots, err = repo.ListSnapshots()
	require.NoError(t, err)
	require.Len(t, snapshots, 1)
	assert.NotEqual(t, failed.LastAttempt.SnapshotID, snapshots[0].SnapshotID)
	assert.Equal(t, snapshots[0].SnapshotID, readStatus(job.StatusPath).LastVerified.SnapshotID)
}

func TestScheduledCancelAfterCreate(t *testing.T) {
	job, repo, _ := scheduledRepo(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	create := job.Create
	job.Create = func(ctx context.Context) (string, error) {
		id, err := create(ctx)
		cancel()
		return id, err
	}
	require.ErrorIs(t, job.Run(ctx), context.Canceled)
	assert.Empty(t, readStatus(job.StatusPath).LastVerified.SnapshotID)
	job.Create = create
	require.NoError(t, job.Run(t.Context()))
	snapshots, err := repo.ListSnapshots()
	require.NoError(t, err)
	assert.Len(t, snapshots, 1)
}

func TestScheduledManualBackupDuringWait(t *testing.T) {
	for _, name := range []string{"same repository", "changed repository"} {
		t.Run(name, func(t *testing.T) {
			job, repo, create := scheduledRepo(t)
			job.Keep = 1
			job.Create = func(context.Context) (string, error) { return "", errors.New("disk full") }
			require.ErrorContains(t, job.Run(t.Context()), "disk full")
			if name == "changed repository" {
				repo, create = newRetentionRepo(t)
				job.Repo = repo.Path()
			}
			job.Begin = func(ctx context.Context) (func(), bool) {
				_, err := create(ctx, "older")
				require.NoError(t, err)
				_, err = create(ctx, "scheduled")
				require.NoError(t, err)
				return func() {}, true
			}
			job.Create = func(ctx context.Context) (string, error) { return create(ctx, "unexpected") }
			before := readStatus(job.StatusPath)
			require.NoError(t, job.Run(t.Context()))
			status := readStatus(job.StatusPath)
			assert.Equal(t, before.LastAttempt, status.LastAttempt)
			snapshots, err := repo.ListSnapshots()
			require.NoError(t, err)
			require.Len(t, snapshots, 2)
			assert.Equal(t, snapshots[1].SnapshotID, status.LastVerified.SnapshotID)
		})
	}
}

func TestScheduledCheckUnavailable(t *testing.T) {
	job, repo, create := scheduledRepo(t)
	id, err := create(t.Context(), "manual")
	require.NoError(t, err)
	lock, err := repo.AcquireExclusiveLock("create", false)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, lock.Release()) })
	job.Create = func(context.Context) (string, error) { return "", errors.New("unexpected create") }
	require.ErrorContains(t, job.Run(t.Context()), "checking snapshot")
	failed := readStatus(job.StatusPath)
	assert.Contains(t, failed.LastAttempt.Error, "checking snapshot")

	require.NoError(t, lock.Release())
	require.NoError(t, job.Run(t.Context()))
	status := readStatus(job.StatusPath)
	assert.Equal(t, verified{SnapshotID: id, CheckedAt: job.Now()}, status.LastVerified)
	assert.Equal(t, failed.LastAttempt, status.LastAttempt)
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
	status := readStatus(job.StatusPath)
	require.NotEmpty(t, status.LastVerified.SnapshotID)
	assert.Contains(t, status.LastAttempt.Error, "pruning packs")
	require.NoError(t, job.Run(t.Context()))
	assert.Equal(t, status, readStatus(job.StatusPath))
}

func TestScheduledCatchUpAndTick(t *testing.T) {
	job, repo, create := scheduledRepo(t)
	_, err := create(t.Context(), "manual")
	require.NoError(t, err)
	now := job.Now()
	job.Now = func() time.Time { return now.AddDate(0, 0, 2) }
	started := make(chan struct{}, 1)
	resume := make(chan struct{})
	scan := job.Create
	job.Create = func(ctx context.Context) (string, error) {
		started <- struct{}{}
		select {
		case <-resume:
			return scan(ctx)
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	results := make(chan error, 2)
	s := scheduler.New(nil)
	t.Cleanup(func() { <-s.Stop().Done() })
	require.NoError(t, s.AddJob(scheduler.Job{Name: "backup", Schedule: job.Schedule, Run: func(ctx context.Context) error {
		err := job.Run(ctx)
		results <- err
		job.Now = func() time.Time { return now }
		return err
	}}))
	for _, want := range []scheduler.JobDisposition{scheduler.JobStarted, scheduler.JobPending} {
		got, err := s.StartJob("backup", false)
		require.NoError(t, err)
		require.Equal(t, want, got)
		if got == scheduler.JobStarted {
			select {
			case <-started:
			case err := <-results:
				require.FailNowf(t, "backup skipped create", "result: %v", err)
			}
		}
	}
	close(resume)
	require.NoError(t, <-results)
	require.NoError(t, <-results)
	snapshots, err := repo.ListSnapshots()
	require.NoError(t, err)
	require.Len(t, snapshots, 2)
	assert.Equal(t, snapshots[1].SnapshotID, readStatus(job.StatusPath).LastVerified.SnapshotID)
}

func TestScheduledEmptyID(t *testing.T) {
	job, _, create := scheduledRepo(t)
	job.Create = func(ctx context.Context) (string, error) {
		_, err := create(ctx, "manual")
		return "", err
	}
	require.ErrorContains(t, job.Run(t.Context()), "empty snapshot ID")
}

func TestWriteCreateSummary(t *testing.T) {
	var out bytes.Buffer
	m := &backup.Manifest{SnapshotID: "abc", BytesAdded: 1024, DurationSeconds: 2}
	require.NoError(t, WriteCreateSummary(&out, m, true))
	assert.JSONEq(t, `{"snapshot_id":"abc"}`, out.String())
	id, err := ScannerResult(out.Bytes(), nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "abc", id)
	out.Reset()
	require.NoError(t, WriteCreateSummary(&out, m, false))
	assert.Equal(t, "Created snapshot abc (parent: initial)\nPacks added: 0\nBytes added: 1.0K\nDuration: 2.0s\n", out.String())
}
