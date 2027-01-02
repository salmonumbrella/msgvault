package backupapi_test

import (
	"context"
	"encoding/json/v2"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/backup"
	"go.kenn.io/msgvault/internal/api/backupapi"
	"go.kenn.io/msgvault/internal/backupcmd"
	"go.kenn.io/msgvault/internal/scheduler"
	"go.kenn.io/msgvault/internal/scheduler/daemonjobs"
)

func TestBackupMediaScheduler(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		jobs := &daemonjobs.Adapter{Primary: scheduler.New(nil), Media: scheduler.New(nil)}
		defer func() { <-jobs.Primary.Stop().Done() }()
		defer func() { <-jobs.Media.Stop().Done() }()
		repo, err := backup.Init(filepath.Join(t.TempDir(), "repo"))
		require.NoError(t, err)
		job := backupcmd.Scheduled{
			Repo: repo.Path(), Requested: new(atomic.Bool), StatusPath: filepath.Join(t.TempDir(), "status.json"),
			Now: time.Now, Logger: slog.New(slog.DiscardHandler),
			Begin: func(context.Context) (func(), bool) { return func() {}, true },
			Create: func(ctx context.Context, tag string) (string, error) {
				assert.Equal(t, "manual", tag)
				<-ctx.Done()
				return "", ctx.Err()
			},
		}
		mux := http.NewServeMux()
		api := humago.New(mux, huma.DefaultConfig("backup", "1"))
		backupapi.Routes(func(context.Context) backupapi.Handler { return backupapi.Handler{Job: job, Scheduler: jobs} }).Register(api)
		request := func(method, path string, want int) string {
			t.Helper()
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, path, nil))
			require.Equal(t, want, w.Code, w.Body.String())
			return w.Body.String()
		}
		assert.Contains(t, request(http.MethodPost, "/backups/run", 409), "backup_not_scheduled")
		job.Schedule = "0 3 * * *"
		require.NoError(t, jobs.Media.AddJob(scheduler.Job{Name: backupcmd.JobName, Schedule: job.Schedule, Run: job.Run}))
		assert.JSONEq(t, `{"disposition":"started"}`, request(http.MethodPost, "/backups/run", 202))
		synctest.Wait()
		assert.Contains(t, job.Status("").Error, "did not finish")
		var out backupapi.BackupStatusResponse
		require.NoError(t, json.Unmarshal([]byte(request(http.MethodGet, "/backups", 200)), &out))
		assert.Equal(t, "running", out.State)
		assert.Empty(t, out.Error)
		assert.True(t, out.AttemptedAt.IsZero())
		assert.False(t, out.NextRun.IsZero())
		require.NoError(t, os.Rename(job.Repo, job.Repo+".offline"))
		var offline backupapi.BackupStatusResponse
		require.NoError(t, json.Unmarshal([]byte(request(http.MethodGet, "/backups", 200)), &offline))
		assert.Equal(t, "running", offline.State)
		assert.Contains(t, offline.Error, "opening backup repository")
		<-jobs.Media.Stop().Done()
		assert.Contains(t, request(http.MethodPost, "/backups/run", 503), "backup_unavailable")
	})
}
