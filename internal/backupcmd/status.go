package backupcmd

import (
	"fmt"
	"slices"
	"time"

	"go.kenn.io/kit/backup"
	"go.kenn.io/msgvault/internal/backupapp"
)

type BackupSnapshot struct {
	SnapshotID string `json:"snapshot_id"`
	CreatedAt  string `json:"created_at"`
	Messages   int64  `json:"messages"`
	BytesAdded int64  `json:"bytes_added"`
	Tag        string `json:"tag,omitempty"`
	Check      string `json:"check" enum:"checked,failed,not_checked"`
}

type BackupStatus struct {
	Repo        string           `json:"repo"`
	Schedule    string           `json:"schedule"`
	Keep        int              `json:"keep"`
	State       string           `json:"state" enum:"none,running,unknown,failed,never_run,overdue,on_time"`
	AttemptedAt time.Time        `json:"attempted_at,omitzero"`
	PruneFailed bool             `json:"prune_failed,omitzero"`
	Error       string           `json:"error,omitempty"`
	Snapshots   []BackupSnapshot `json:"snapshots"`
}

func (b Scheduled) Status(jobError string) BackupStatus {
	out := BackupStatus{Repo: b.Repo, Schedule: b.Schedule, Keep: b.Keep, State: "none"}
	if b.Repo == "" {
		return out
	}
	out.State = "unknown"
	if err := b.fillStatus(&out, jobError); err != nil {
		out.Error = err.Error()
	}
	return out
}

func (b Scheduled) fillStatus(out *BackupStatus, jobError string) error {
	r, err := backup.Open(b.Repo)
	if err != nil {
		return fmt.Errorf("opening backup repository: %w", err)
	}
	snapshots, err := r.ListSnapshots()
	if err != nil {
		return fmt.Errorf("listing snapshots: %w", err)
	}
	slices.Reverse(snapshots)
	status, readErr := b.readStatus()
	for _, m := range snapshots {
		stats, err := backupapp.ParseStats(m.Stats)
		if err != nil {
			return fmt.Errorf("snapshot %s: parsing manifest stats: %w", m.SnapshotID, err)
		}
		check := "not_checked"
		if m.SnapshotID == status.LastVerified.SnapshotID {
			check = "checked"
		} else if status.FailedChecks[m.SnapshotID] != "" {
			check = "failed"
		}
		out.Snapshots = append(out.Snapshots, BackupSnapshot{
			SnapshotID: m.SnapshotID, CreatedAt: m.CreatedAt, Messages: stats.Messages,
			BytesAdded: m.BytesAdded, Tag: m.Options.Tag, Check: check,
		})
	}
	if readErr != nil {
		return fmt.Errorf("reading backup status: %w", readErr)
	}
	// The job may have failed to save its attempt, leaving an older result on disk.
	last := status.LastAttempt
	if jobError != "" && jobError != last.Error {
		out.State, out.Error = "failed", jobError
		return nil
	}
	var latest *backup.Manifest
	if len(snapshots) > 0 {
		latest = snapshots[0]
	}
	created, err := snapshotTime(latest)
	if err != nil {
		return err
	}
	if last.Error != "" && !last.PruneFailed && (last.SnapshotID == "" || last.SnapshotID != status.LastVerified.SnapshotID) {
		if latest == nil || latest.SnapshotID == last.SnapshotID || !created.After(last.At) {
			out.State, out.Error, out.AttemptedAt = "failed", last.Error, last.At
			return nil
		}
	}
	if latest != nil && out.Snapshots[0].Check == "failed" {
		out.State, out.Error = "failed", status.FailedChecks[latest.SnapshotID]
		return nil
	}
	if last.PruneFailed {
		out.Error, out.PruneFailed = last.Error, true
	}
	if latest == nil {
		out.State = "never_run"
	} else if b.Schedule != "" {
		now := b.Now()
		due, err := b.due(latest, now)
		if err != nil {
			return err
		}
		out.State = "on_time"
		if due && !created.After(now) {
			out.State = "overdue"
		}
	}
	return nil
}
