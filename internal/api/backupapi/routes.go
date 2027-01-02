// Package backupapi exposes the daemon's backup job to the owner.
package backupapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/backupcmd"
	"go.kenn.io/msgvault/internal/scheduler"
)

type BackupStatusResponse struct {
	backupcmd.BackupStatus

	NextRun time.Time `json:"next_run,omitzero"`
}

type StartBackupResponse struct {
	Disposition scheduler.JobDisposition `json:"disposition"`
}

type Handler struct {
	Job       backupcmd.Scheduled
	Scheduler interface {
		JobStatus() []scheduler.JobStatus
		IsJobScheduled(name string) bool
		StartJob(name string, manual bool) (scheduler.JobDisposition, error)
	}
}

type Routes func(context.Context) Handler

func (resolve Routes) Register(api huma.API) {
	get := apiwire.NewOperation("getBackupStatus", http.MethodGet, "/backups", "Get backup status and snapshots")
	get.Responses = apiwire.JSONResponsesFor[BackupStatusResponse](api, http.StatusOK)
	apiwire.RegisterRawRoute(api, get, func(w http.ResponseWriter, r *http.Request) {
		resolve(r.Context()).status(w)
	})
	post := apiwire.NewOperation("startBackup", http.MethodPost, "/backups/run", "Start a backup now")
	post.Responses = apiwire.JSONResponsesFor[StartBackupResponse](api, http.StatusAccepted)
	apiwire.AddErrorResponses(api, post.Responses, http.StatusConflict, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, post, func(w http.ResponseWriter, r *http.Request) {
		resolve(r.Context()).start(w)
	})
}

func (h Handler) currentJob() scheduler.JobStatus {
	if h.Scheduler != nil {
		for _, job := range h.Scheduler.JobStatus() {
			if job.Name == backupcmd.JobName {
				return job
			}
		}
	}
	return scheduler.JobStatus{}
}

func (h Handler) status(w http.ResponseWriter) {
	current := h.currentJob()
	out := BackupStatusResponse{BackupStatus: h.Job.Status(current.LastError), NextRun: current.NextRun}
	if out.State != "none" && (current.Running || current.Queued || current.Pending) {
		if out.State != "unknown" {
			out.Error = ""
		}
		out.State, out.PruneFailed, out.AttemptedAt = "running", false, time.Time{}
	}
	apiwire.WriteJSON(w, http.StatusOK, out)
}

func (h Handler) start(w http.ResponseWriter) {
	if h.Scheduler == nil || !h.Scheduler.IsJobScheduled(backupcmd.JobName) {
		apiwire.WriteError(w, http.StatusConflict, "backup_not_scheduled", "No backup schedule is in use. Set one, then restart msgvault.")
		return
	}
	h.Job.Requested.Store(true)
	disposition, err := h.Scheduler.StartJob(backupcmd.JobName, false)
	if err != nil {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "backup_unavailable", err.Error())
		return
	}
	apiwire.WriteJSON(w, http.StatusAccepted, StartBackupResponse{disposition})
}
