package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type dailyNoteListGateKey struct{}

type dailyNoteListGate struct {
	mu          sync.Mutex
	queryCount  int
	firstClosed chan struct{}
	atSecond    chan struct{}
	allowSecond chan struct{}
	closeFirst  sync.Once
	release     sync.Once
}

func newDailyNoteListGate() *dailyNoteListGate {
	return &dailyNoteListGate{
		firstClosed: make(chan struct{}),
		atSecond:    make(chan struct{}),
		allowSecond: make(chan struct{}),
	}
}

func (g *dailyNoteListGate) nextQuery() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.queryCount++
	return g.queryCount
}

func (g *dailyNoteListGate) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.queryCount
}

func (g *dailyNoteListGate) releaseSecond() {
	g.release.Do(func() { close(g.allowSecond) })
}

type dailyNoteGateConnector struct {
	driver.Connector
}

func (c *dailyNoteGateConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &dailyNoteGateConn{Conn: conn}, nil
}

type dailyNoteGateConn struct {
	driver.Conn
}

func (c *dailyNoteGateConn) QueryContext(
	ctx context.Context, query string, args []driver.NamedValue,
) (driver.Rows, error) {
	queryer, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	gate, armed := ctx.Value(dailyNoteListGateKey{}).(*dailyNoteListGate)
	if !armed {
		return queryer.QueryContext(ctx, query, args)
	}
	queryNumber := gate.nextQuery()
	if queryNumber == 2 {
		close(gate.atSecond)
		select {
		case <-gate.allowSecond:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	rows, err := queryer.QueryContext(ctx, query, args)
	if err != nil || queryNumber != 1 {
		return rows, err
	}
	return &dailyNoteGateRows{Rows: rows, gate: gate}, nil
}

func (c *dailyNoteGateConn) ExecContext(
	ctx context.Context, query string, args []driver.NamedValue,
) (driver.Result, error) {
	if execer, ok := c.Conn.(driver.ExecerContext); ok {
		return execer.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *dailyNoteGateConn) PrepareContext(
	ctx context.Context, query string,
) (driver.Stmt, error) {
	if preparer, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return preparer.PrepareContext(ctx, query)
	}
	return c.Prepare(query)
}

func (c *dailyNoteGateConn) BeginTx(
	ctx context.Context, opts driver.TxOptions,
) (driver.Tx, error) {
	if beginner, ok := c.Conn.(driver.ConnBeginTx); ok {
		return beginner.BeginTx(ctx, opts)
	}
	return nil, errors.New("wrapped PostgreSQL connection does not implement ConnBeginTx")
}

func (c *dailyNoteGateConn) Ping(ctx context.Context) error {
	if pinger, ok := c.Conn.(driver.Pinger); ok {
		return pinger.Ping(ctx)
	}
	return nil
}

func (c *dailyNoteGateConn) ResetSession(ctx context.Context) error {
	if resetter, ok := c.Conn.(driver.SessionResetter); ok {
		return resetter.ResetSession(ctx)
	}
	return nil
}

func (c *dailyNoteGateConn) IsValid() bool {
	if validator, ok := c.Conn.(driver.Validator); ok {
		return validator.IsValid()
	}
	return true
}

func (c *dailyNoteGateConn) CheckNamedValue(value *driver.NamedValue) error {
	if checker, ok := c.Conn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

type dailyNoteGateRows struct {
	driver.Rows

	gate *dailyNoteListGate
}

func (r *dailyNoteGateRows) Close() error {
	err := r.Rows.Close()
	r.gate.closeFirst.Do(func() { close(r.gate.firstClosed) })
	return err
}

func newGatedPostgresStore(t *testing.T) *Store {
	t.Helper()
	base := newPGStoreInternal(t)
	config, err := postgresConnConfig(base.dbPath, false)
	require.NoError(t, err)
	baseConnector := stdlib.GetConnector(*config)
	db := sql.OpenDB(&dailyNoteGateConnector{Connector: baseConnector})
	db.SetMaxOpenConns(8)

	replaceTestStoreDB(t, base, db)
	return base
}

// TestDailyNotePersonListingUsesOneSnapshot observes production statements at
// the database driver boundary. If listing regresses to "page, then targets",
// the harness pauses the second statement until deletion has cascaded the
// target row; the statement count and returned target set both fail.
func TestDailyNotePersonListingUsesOneSnapshot(t *testing.T) {
	dbURL := os.Getenv("MSGVAULT_TEST_DB")
	if !IsPostgresURL(dbURL) {
		t.Skip("PostgreSQL DB-boundary interleaving test")
	}
	assert := assert.New(t)
	require := require.New(t)
	gate := newDailyNoteListGate()
	defer gate.releaseSecond()
	st := newGatedPostgresStore(t)

	firstParticipant, err := st.EnsureParticipant(
		"snapshot-first@example.invalid", "Test First", "example.invalid",
	)
	require.NoError(err)
	first, _, err := st.CreatePersonFromParticipant(firstParticipant)
	require.NoError(err)
	secondParticipant, err := st.EnsureParticipant(
		"snapshot-second@example.invalid", "Test Second", "example.invalid",
	)
	require.NoError(err)
	second, _, err := st.CreatePersonFromParticipant(secondParticipant)
	require.NoError(err)
	entry, err := st.CreateDailyNoteEntry(DailyNoteEntryInput{
		LocalDate: "2026-08-07",
		Body:      "snapshot entry",
		PersonIDs: []int64{first.ID, second.ID},
	})
	require.NoError(err)

	type listResult struct {
		entries []DailyNoteEntry
		err     error
	}
	result := make(chan listResult, 1)
	ctx, cancel := context.WithTimeout(
		context.WithValue(t.Context(), dailyNoteListGateKey{}, gate),
		5*time.Second,
	)
	defer cancel()
	go func() {
		entries, err := st.ListDailyNoteEntriesForPersonContext(
			ctx, first.ID, "2026-08-07", 10, 0,
		)
		result <- listResult{entries: entries, err: err}
	}()

	select {
	case <-gate.firstClosed:
	case <-time.After(5 * time.Second):
		require.FailNow("first listing statement did not finish")
	}
	require.NoError(st.DeletePerson(first.ID, first.Revision))
	gate.releaseSecond()

	select {
	case listed := <-result:
		require.NoError(listed.err)
		require.Len(listed.entries, 1)
		assert.Equal(entry.ID, listed.entries[0].ID)
		assert.Equal([]int64{first.ID, second.ID}, listed.entries[0].PersonIDs)
	case <-time.After(5 * time.Second):
		require.FailNow("listing did not finish")
	}
	assert.Equal(1, gate.count(),
		"listing issued %d database statements", gate.count())
}

func (g *dailyNoteListGate) pauseAtSecond(ctx context.Context, t *testing.T, run func(context.Context) error) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- run(context.WithValue(ctx, dailyNoteListGateKey{}, g)) }()
	select {
	case <-g.atSecond:
	case err := <-done:
		require.FailNowf(t, "operation ended before second query", "error: %v", err)
	case <-ctx.Done():
		require.NoError(t, ctx.Err())
	}
	return done
}

func TestDailyNoteEditLocksPeopleBeforeTargets(t *testing.T) {
	if !IsPostgresURL(os.Getenv("MSGVAULT_TEST_DB")) {
		t.Skip("PostgreSQL DB-boundary interleaving test")
	}
	gate := newDailyNoteListGate()
	st := newGatedPostgresStore(t)
	a := inferencePerson(t, st, "survivor@example.com")
	b := inferencePerson(t, st, "absorbed@example.com")
	entry, err := st.CreateDailyNoteEntry(DailyNoteEntryInput{
		LocalDate: "2026-10-13", Body: "original", PersonIDs: []int64{b.ID},
	})
	require.NoError(t, err)

	// Pause the edit at its person lookup. A merge must still be free to
	// move the target while holding the person locks.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := gate.pauseAtSecond(ctx, t, func(ctx context.Context) error {
		_, err := st.UpdateDailyNoteEntryContext(ctx, entry.ID, DailyNoteEntryUpdate{Body: new("edited")})
		return err
	})
	_, err = st.MergePersonsContext(ctx, PersonMergeRequest{
		SurvivorID: a.ID, AbsorbedID: b.ID, ExpectedSurvivorRevision: a.Revision,
		ExpectedAbsorbedRevision: b.Revision, IdempotencyKey: "merge-during-edit", Actor: "owner",
	})
	gate.releaseSecond()
	editErr := <-done
	require.NoError(t, err)
	assert.ErrorIs(t, editErr, ErrPersonNotFound)
}

func TestDailyNoteEditWithReminder(t *testing.T) {
	if !IsPostgresURL(os.Getenv("MSGVAULT_TEST_DB")) {
		t.Skip("PostgreSQL DB-boundary interleaving test")
	}
	gate := newDailyNoteListGate()
	st := newGatedPostgresStore(t)
	person := inferencePerson(t, st, "alex@example.com")
	entry, err := st.CreateDailyNoteEntry(DailyNoteEntryInput{
		LocalDate: "2026-10-13", Body: "original", PersonIDs: []int64{person.ID},
	})
	require.NoError(t, err)

	// Pause the edit at its person lookup. It holds the note lock.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := gate.pauseAtSecond(ctx, t, func(ctx context.Context) error {
		_, err := st.UpdateDailyNoteEntryContext(ctx, entry.ID, DailyNoteEntryUpdate{Body: new("edited")})
		return err
	})
	// Let the reminder lock the person before either operation continues.
	reminder := newDailyNoteListGate()
	saved := reminder.pauseAtSecond(ctx, t, func(ctx context.Context) error {
		_, err := st.CreatePersonReminderContext(ctx, PersonReminderInput{
			PersonID: person.ID, Title: "Call", DueDate: "2026-10-14", SourceEntryID: &entry.ID,
		})
		return err
	})
	gate.releaseSecond()
	reminder.releaseSecond()
	assert.NoError(t, <-saved)
	assert.NoError(t, <-done)
}
