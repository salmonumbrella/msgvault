package backupapi_test

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
		job := backupcmd.Scheduled{Repo: t.TempDir(), Requested: new(atomic.Bool)}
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
		require.NoError(t, jobs.Media.AddJob(scheduler.Job{Name: backupcmd.JobName, Schedule: job.Schedule, Run: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}}))
		assert.JSONEq(t, `{"disposition":"started"}`, request(http.MethodPost, "/backups/run", 202))
		synctest.Wait()
		assert.True(t, job.Requested.Load())
		var out backupapi.BackupStatusResponse
		require.NoError(t, json.Unmarshal([]byte(request(http.MethodGet, "/backups", 200)), &out))
		assert.True(t, out.Running)
		assert.False(t, out.NextRun.IsZero())
		assert.Equal(t, "unknown", out.State)
		assert.Contains(t, out.Error, "opening backup repository")
		<-jobs.Media.Stop().Done()
		assert.Contains(t, request(http.MethodPost, "/backups/run", 503), "backup_unavailable")
		assert.False(t, job.Requested.Load())
	})
}
