package sweep_test

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/peoplesweep"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/sweep"
	"go.kenn.io/msgvault/internal/testutil/brieftest"
)

func TestNoteCaptureRecovery(t *testing.T) {
	ctx := t.Context()
	j := brieftest.NewJournal(t, true, false)
	st := j.Store
	j.InsertMessage(t, "note-recovery", "chat", j.AliceID, brieftest.SweepBudgetNow())
	reconcilePersonSweepFixture(t, j, peoplesweep.SourceConversationText)
	f := brieftest.SweepBudget{Store: st, Work: sweep.New(st), RunID: "capture", AttemptID: "attempt", PersonID: j.AlicePersonID}
	start := peoplesweep.StartRun{ID: f.RunID, Kind: peoplesweep.RunManual, Mode: peoplesweep.RunIncremental,
		ProgramFingerprint: peoplesweep.NoteCaptureProgramFingerprint(), CatalogFingerprint: "catalog", ProviderFingerprint: "provider", StartedAt: brieftest.SweepBudgetNow()}
	_, err := f.Work.StartPersonSweepRun(ctx, start)
	require.NoError(t, err)
	attempt := peoplesweep.StartAttempt{ID: f.AttemptID, RunID: f.RunID, PersonID: f.PersonID, Mode: start.Mode, CursorEnvelope: []peoplesweep.GenerationCursor{}, EnvelopeHash: fmt.Sprintf("%x", sha256.Sum256([]byte("[]"))), StartedAt: start.StartedAt}
	require.NoError(t, f.Work.StartPersonSweepAttempt(ctx, attempt))
	req := sweepReservation(f, 0, 250, "provider", generousSweepBudget())
	req.Purpose = peoplesweep.ProviderCallPurposeNoteCapture
	lead, err := f.Work.ReservePersonSweepBudget(ctx, req)
	require.NoError(t, err)
	entry, err := st.CreateDailyNoteEntryContext(ctx, store.DailyNoteEntryInput{LocalDate: testSweepUTCDate, Body: "Lunch", PersonIDs: []int64{f.PersonID}})
	require.NoError(t, err)
	snap, err := st.ReadNoteSnapshot(ctx, f.PersonID, entry.ID)
	require.NoError(t, err)
	id, err := st.StartNoteCapture(ctx, f.RunID, snap)
	require.NoError(t, err)
	lease := peoplesweep.Lease{PersonID: f.PersonID}
	require.NoError(t, f.Work.MarkPersonSweepBudgetStarted(ctx, lead, lease))
	brieftest.ClaimSweep(t, st, "nightly")
	req.CallOrdinal = 1
	req.InputHash = strings.Repeat("d", 64)
	req.Purpose = peoplesweep.ProviderCallPurposeBriefRepair
	_, err = f.Work.ReservePersonSweepBudget(ctx, req)
	require.Error(t, err)
	req.Purpose = peoplesweep.ProviderCallPurposeNoteCaptureRepair
	repair, err := f.Work.ReservePersonSweepBudget(ctx, req)
	require.NoError(t, err)
	require.NoError(t, f.Work.MarkPersonSweepBudgetStarted(ctx, repair, lease))
	recovered, err := f.Work.RecoverPersonSweepRunsContext(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), recovered)
	var requests int
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT actual_requests FROM person_sweep_runs WHERE id='capture'").Scan(&requests))
	assert.Equal(t, 2, requests)
	capture, err := st.GetNoteCaptureContext(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "failed", capture.Status)
	assert.Equal(t, "lease_lost", capture.FailureClass)
	status, err := f.Work.PersonSweepOperationalStatus(ctx)
	require.NoError(t, err)
	assert.Empty(t, status.LastFailure)
	runs, err := f.Work.ListPersonSweepRuns(ctx, peoplesweep.RunFilter{Limit: 1})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, f.RunID, runs[0].ID)
}

func TestNoteCapturePurposeUpgrade(t *testing.T) {
	ctx := t.Context()
	f := brieftest.NewSweepBudget(t, "note-upgrade")
	st := f.Store
	installLegacyPersonSweepBatchPurpose(t, st, `CHECK ((call_ordinal=0 AND purpose IN ('primary','brief')) OR (call_ordinal=1 AND purpose IN ('repair','brief_repair')))`)
	insert := func(batch, ordinal int, purpose string) error {
		_, err := st.DB().ExecContext(ctx, st.Rebind(`INSERT INTO person_sweep_batches
 (attempt_id,batch_ordinal,call_ordinal,purpose,utc_day,reservation_id,budget_fingerprint,input_hash,item_count,status,reserved_requests,reserved_input_tokens,reserved_output_tokens,reserved_cost_micro_usd)
 VALUES (?,?,?,?,?,?,'budget',?,1,'reserved',1,10,10,10)`), f.AttemptID, batch, ordinal, purpose, testSweepUTCDate, purpose, strings.Repeat("a", 64))
		return err
	}
	require.NoError(t, insert(0, 0, "primary"))
	require.NoError(t, insert(1, 0, "brief"))
	require.NoError(t, insert(1, 1, "brief_repair"))
	require.Error(t, insert(2, 0, "note_capture"))
	_, err := st.DB().ExecContext(ctx, "DELETE FROM applied_migrations WHERE name='person_sweep_batch_purpose_v3'")
	require.NoError(t, err)
	require.NoError(t, st.InitSchema())
	require.NoError(t, insert(2, 0, "note_capture"))
	require.NoError(t, insert(2, 1, "note_capture_repair"))
	require.Error(t, insert(3, 1, "note_capture"))
	var rows int
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM person_sweep_batches WHERE purpose IN ('primary','brief','brief_repair')").Scan(&rows))
	assert.Equal(t, 3, rows)
}
