package store_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/peoplesweep"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestReserveCommitmentBudgetCountsTheRestOfTheRun(t *testing.T) {
	require := require.New(t)
	f := newPersonSweepBudgetFixture(t, "promises")
	budget := generousSweepBudget()
	_, err := f.store.ReservePersonSweepBudget(t.Context(), sweepReservation(f, 0, 100, "provider-fingerprint", budget))
	require.NoError(err)
	reserve := func(personID int64, budget peoplesweep.BudgetConfig) error {
		return f.store.ReserveCommitmentBudget(t.Context(), peoplesweep.CommitmentReservation{
			RunID: f.runID, PersonID: personID, UTCDate: testSweepUTCDate, Budget: budget,
			Estimate: peoplesweep.Usage{Requests: 1, InputTokens: 1, OutputTokens: 1},
		})
	}

	onePerPerson := budget
	onePerPerson.MaxRequestsPerPerson = 1
	require.ErrorIs(reserve(f.personID, onePerPerson), peoplesweep.ErrPersonBudgetExceeded)
	require.NoError(reserve(f.personID+1, onePerPerson), "another person still has room")

	tooSmall := budget
	tooSmall.MaxInputTokensPerPerson = 0
	require.ErrorIs(reserve(f.personID+1, tooSmall), peoplesweep.ErrPersonBudgetExceeded,
		"a call larger than one person's share says nothing about the run")

	onePerRun := budget
	onePerRun.MaxRequestsPerRun = 1
	err = reserve(f.personID+1, onePerRun)
	require.ErrorIs(err, peoplesweep.ErrBudgetExceeded)
	require.NotErrorIs(err, peoplesweep.ErrPersonBudgetExceeded)

	twoPerDay := budget
	twoPerDay.MaxRequestsPerDay = 2
	err = reserve(f.personID+1, twoPerDay)
	require.ErrorIs(err, peoplesweep.ErrBudgetExceeded)
	require.NotErrorIs(err, peoplesweep.ErrPersonBudgetExceeded)
}

func TestSaveCommitmentReadsLocksBody(t *testing.T) {
	f := storetest.New(t)
	if !f.Store.IsPostgreSQL() {
		t.Skip("PostgreSQL row locks")
	}
	require := require.New(t)
	ctx := t.Context()
	const body = "I'll call."
	id := f.PersistEmail(storetest.EmailSpec{Thread: "call", From: "alex@example.test",
		To: []string{"me@example.test"}, Body: body, SentAt: time.Now()})
	// Pause the save at the insert, after it has checked the body hash.
	blocker, err := f.Store.DB().BeginTx(ctx, nil)
	require.NoError(err)
	defer func() { _ = blocker.Rollback() }()
	_, err = blocker.ExecContext(ctx, `LOCK TABLE message_commitments IN SHARE MODE`)
	require.NoError(err)
	done := make(chan error, 1)
	go func() {
		done <- f.Store.SaveCommitmentReads(ctx, []peoplesweep.CommitmentRead{{
			MessageID: id, BodySHA256: store.CommitmentBodyHash(body),
			Promises: []peoplesweep.CommitmentPromise{{Quote: body, End: int64(len(body))}},
		}})
	}()
	waitForPostgreSQLLockWait(t, f.Store, "%INSERT INTO message_commitments%")
	// A body edit needs this same row lock.
	_, lockErr := blocker.ExecContext(ctx, `SELECT message_id FROM message_bodies
		WHERE message_id = $1 FOR NO KEY UPDATE NOWAIT`, id)
	require.NoError(blocker.Rollback())
	require.NoError(<-done)
	var pgErr *pgconn.PgError
	require.ErrorAs(lockErr, &pgErr)
	require.Equal("55P03", pgErr.Code)
}
