package backupcmd

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync/atomic"
	"time"

	"go.kenn.io/kit/backup"
	"go.kenn.io/msgvault/internal/backupapp"
	"go.kenn.io/msgvault/internal/clioutput"
	"go.kenn.io/msgvault/internal/cronexpr"
	"go.kenn.io/msgvault/internal/fileutil"
)

type createResult struct {
	SnapshotID string `json:"snapshot_id"`
}

func WriteCreateSummary(out io.Writer, m *backup.Manifest, asJSON bool) error {
	if asJSON {
		return clioutput.WriteCompactJSON(out, createResult{m.SnapshotID})
	}
	parent := m.ParentID
	if parent == "" {
		parent = "initial"
	}
	_, err := fmt.Fprintf(out, "Created snapshot %s (parent: %s)\nPacks added: %d\nBytes added: %s\nDuration: %.1fs\n",
		m.SnapshotID, parent, len(m.NewPacks), clioutput.FormatSize(m.BytesAdded), m.DurationSeconds)
	if err != nil {
		return fmt.Errorf("write snapshot summary: %w", err)
	}
	return nil
}

// ScannerResult prefers the last CLI diagnostic over a generic exit error.
// The stderr tail can also contain logs and a partial first line.
func ScannerResult(stdout, stderr []byte, runErr error) (string, error) {
	if runErr != nil {
		for line := range bytes.Lines(stderr) {
			var record struct {
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(line, &record) == nil && record.Error.Message != "" {
				runErr = errors.New(record.Error.Message)
			}
		}
		return "", runErr
	}
	var result createResult
	if err := json.Unmarshal(stdout, &result); err != nil {
		return "", fmt.Errorf("reading backup result: %w", err)
	}
	return result.SnapshotID, nil
}

const JobName = "backup"

// Scheduled runs at startup, on cron ticks, and when the owner asks for a backup. The scheduler serializes runs.
type Scheduled struct {
	Repo, Schedule, StatusPath, Version string
	Keep                                int
	Begin                               func(context.Context) (func(), bool)
	Create                              func(context.Context, string) (string, error)
	Requested                           *atomic.Bool
	Now                                 func() time.Time
	Logger                              *slog.Logger
}

type attempt struct {
	PruneFailed bool      `json:"prune_failed"`
	At          time.Time `json:"at"`
	SnapshotID  string    `json:"snapshot_id"`
	Error       string    `json:"error"`
}

type verified struct {
	SnapshotID string    `json:"snapshot_id"`
	CheckedAt  time.Time `json:"checked_at"`
}

type backupStatus struct {
	FailedChecks map[string]string `json:"failed_checks,omitempty"`
	Repo         string            `json:"repo"`
	LastAttempt  attempt           `json:"last_attempt"`
	LastVerified verified          `json:"last_verified"`
}

func (b Scheduled) readStatus() (backupStatus, error) {
	empty := backupStatus{Repo: b.Repo}
	data, err := os.ReadFile(b.StatusPath)
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	var status backupStatus
	if err == nil {
		err = json.Unmarshal(data, &status)
	}
	if err != nil || status.Repo != b.Repo {
		return empty, err
	}
	return status, nil
}

func (s backupStatus) save(path string) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return fileutil.SecureReplaceFile(path, data, 0600)
}

func (b Scheduled) repositoryDue(ctx context.Context, status *backupStatus, now time.Time, requested bool) (*backup.Repo, *backup.Manifest, bool, error) {
	r, err := backup.Open(b.Repo)
	if err != nil {
		return nil, nil, false, fmt.Errorf("opening backup repository: %w", err)
	}
	latest, err := r.LatestSnapshot()
	if err != nil {
		return nil, nil, false, fmt.Errorf("reading newest snapshot: %w", err)
	}
	if requested {
		return r, latest, true, nil
	}
	due, err := b.uncovered(ctx, r, latest, status, now)
	return r, latest, due, err
}

// uncovered walks back from m for a usable snapshot made since the last
// scheduled time. Tags and past failures don't show whether one is usable.
func (b Scheduled) uncovered(ctx context.Context, r *backup.Repo, m *backup.Manifest, status *backupStatus, now time.Time) (bool, error) {
	for {
		due, err := b.due(m, now)
		if err != nil || due || m.SnapshotID == status.LastVerified.SnapshotID {
			return due, err
		}
		problem, err := b.quickCheck(ctx, r, m.SnapshotID, status)
		if err != nil || problem == "" {
			return false, err
		}
		b.Logger.Error("Backup snapshot failed its check", "snapshot_id", m.SnapshotID, "problem", problem)
		// No parent, or an unreadable one, loads as nil: nothing covers the slot.
		m, _ = r.LoadManifest(m.ParentID)
	}
}

func snapshotTime(latest *backup.Manifest) (time.Time, error) {
	if latest == nil {
		return time.Time{}, nil
	}
	created, err := time.Parse(time.RFC3339, latest.CreatedAt)
	if err != nil {
		return time.Time{}, fmt.Errorf("reading snapshot timestamp: %w", err)
	}
	return created, nil
}

func (b Scheduled) due(latest *backup.Manifest, now time.Time) (bool, error) {
	if latest == nil {
		return true, nil
	}
	created, err := snapshotTime(latest)
	if err != nil {
		return false, err
	}
	schedule, err := cronexpr.Parser.Parse(b.Schedule)
	if err != nil {
		return false, fmt.Errorf("parsing backup schedule: %w", err)
	}
	next := schedule.Next(created.In(time.Local))
	return created.After(now) || (!next.IsZero() && !next.After(now)), nil
}

func (b Scheduled) Run(ctx context.Context) (err error) {
	release, ok := b.Begin(ctx)
	if !ok {
		return ctx.Err()
	}
	defer release()
	defer func() {
		if err != nil {
			b.Logger.Error("Backup failed", "error", err)
		}
	}()
	requested := b.Requested.Swap(false)
	status, _ := b.readStatus()
	now := b.Now().UTC()
	r, latest, due, err := b.repositoryDue(ctx, &status, now, requested)
	if err == nil && !due {
		return status.save(b.StatusPath)
	}

	// Kit spaces snapshots at least a second apart, sometimes ahead of the clock.
	if created, parseErr := snapshotTime(latest); parseErr != nil {
		err = parseErr
	} else if created.After(now) {
		now = created
	}
	// Record the attempt before create so an interruption stays visible.
	status.LastAttempt = attempt{At: now, Error: "backup did not finish"}
	defer func() {
		status.LastAttempt.Error = ""
		if err != nil {
			status.LastAttempt.Error = err.Error()
		}
		err = errors.Join(err, status.save(b.StatusPath))
	}()
	if err != nil {
		return err
	}
	if err = status.save(b.StatusPath); err != nil {
		return err
	}
	tag := "scheduled"
	if requested {
		tag = "manual"
	}
	id, err := b.Create(ctx, tag)
	status.LastAttempt.SnapshotID = id
	if err != nil {
		return err
	}
	problem, err := b.quickCheck(ctx, r, id, &status)
	if err != nil {
		return err
	}
	if problem != "" {
		return fmt.Errorf("checking snapshot %s: %s", id, problem)
	}
	if b.Keep == 0 {
		return nil
	}
	_, err = applyBackupRetention(ctx, r, backupapp.New(b.Version), b.Keep, false, false)
	status.LastAttempt.PruneFailed = err != nil
	return err
}

// quickCheck returns snapshot problems separately from a failure to run the check.
func (b Scheduled) quickCheck(ctx context.Context, r *backup.Repo, id string, status *backupStatus) (string, error) {
	result, err := backup.Verify(ctx, r, backupapp.New(b.Version), backup.VerifyOptions{SnapshotID: id, Quick: true})
	if err != nil {
		return "", fmt.Errorf("checking snapshot %s: %w", id, err)
	}
	if len(result.Problems) > 0 {
		if status.FailedChecks == nil {
			status.FailedChecks = make(map[string]string)
		}
		status.FailedChecks[id] = result.Problems[0].Detail
		return status.FailedChecks[id], nil
	}
	delete(status.FailedChecks, id)
	status.LastVerified = verified{SnapshotID: id, CheckedAt: b.Now().UTC()}
	return "", nil
}
