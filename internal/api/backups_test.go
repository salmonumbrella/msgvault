package api

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/apiprotocol"
	"go.kenn.io/msgvault/internal/backupcmd"
	"go.kenn.io/msgvault/internal/scheduler"
)

func TestBackupRoutesOwnerOnly(t *testing.T) {
	t.Parallel()
	srv, reg := newAgentTokenTestServer(t)
	src := agentgrant.SourceRef{ID: 1, Type: "imap", Identifier: "alice@example.com"}
	_, token, _, err := reg.Issue("reader", []agentgrant.Permission{agentgrant.PermissionSearchRead}, []agentgrant.SourceRef{src}, time.Time{})
	require.NoError(t, err)
	f := newRemoteClientFixture(t, false)
	jobs := newMockScheduler()
	jobs.scheduledJobs = map[string]bool{backupcmd.JobName: true}
	jobs.startJobFn = func(_ string, manual bool) (scheduler.JobDisposition, error) {
		assert.False(t, manual)
		return scheduler.JobStarted, nil
	}
	f.srv.scheduler = jobs
	f.srv.backups.Requested = new(atomic.Bool)
	release, ok := f.srv.operationGate.BeginWork()
	require.True(t, ok)
	defer release()
	resume, err := f.srv.backupReads.Pause(t.Context(), backupFreezeReadGraceTimeout, f.srv.clockNow, f.srv.logger)
	require.NoError(t, err)
	defer resume()
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/api/v1/backups", http.StatusOK},
		{http.MethodPost, "/api/v1/backups/run", http.StatusAccepted},
	} {
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil)
		req.Header.Set(apiprotocol.AgentTokenHeader, token)
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
		assert.Equal(t, http.StatusForbidden, f.do(t, remoteClientTestReaderKey, tc.method, tc.path, "").Code)
		owner := f.do(t, remoteClientTestOwnerKey, tc.method, tc.path, "")
		assert.Equal(t, tc.want, owner.Code, owner.Body.String())
	}
	assert.Equal(t, []string{backupcmd.JobName}, jobs.startedJobs)
}
