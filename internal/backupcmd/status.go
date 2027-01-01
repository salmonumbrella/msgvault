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
	State       string           `json:"state" enum:"none,unknown,failed,never_run,overdue,on_time"`
	CheckFailed bool             `json:"check_failed"`
	PruneFailed bool             `json:"prune_failed"`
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
	last := status.LastAttempt
	failed := last.Error != "" && !last.PruneFailed &&
		(last.SnapshotID == "" || last.SnapshotID != status.LastVerified.SnapshotID)
	for _, m := range snapshots {
		stats, err := backupapp.ParseStats(m.Stats)
		if err != nil {
			return fmt.Errorf("snapshot %s: parsing manifest stats: %w", m.SnapshotID, err)
		}
		check := "not_checked"
		if m.SnapshotID == status.LastVerified.SnapshotID {
			check = "checked"
		} else if m.SnapshotID == last.SnapshotID && last.CheckFailed {
			check = "failed"
		}
		out.Snapshots = append(out.Snapshots, BackupSnapshot{
			SnapshotID: m.SnapshotID, CreatedAt: m.CreatedAt, Messages: stats.Messages,
			BytesAdded: m.BytesAdded, Tag: m.Options.Tag, Check: check,
		})
		// The failed attempt may itself have published a snapshot.
		if failed && m.SnapshotID != last.SnapshotID {
			created, err := time.Parse(time.RFC3339, m.CreatedAt)
			if err != nil {
				return fmt.Errorf("reading snapshot timestamp: %w", err)
			}
			if created.After(last.At) {
				failed = false
			}
		}
	}
	if readErr != nil {
		return fmt.Errorf("reading backup status: %w", readErr)
	}
	// The job may have failed to save its attempt, leaving an older result on disk.
	if jobError != "" && jobError != last.Error {
		failed = true
		out.Error = jobError
	} else if failed || last.PruneFailed {
		out.Error, out.CheckFailed, out.PruneFailed = last.Error, last.CheckFailed, last.PruneFailed
	}
	switch {
	case failed:
		out.State = "failed"
	case len(snapshots) == 0:
		out.State = "never_run"
	case b.Schedule != "":
		due, err := b.due(snapshots[0], b.Now())
		if err != nil {
			return err
		}
		out.State = "on_time"
		if due {
			out.State = "overdue"
		}
	}
	return nil
}
