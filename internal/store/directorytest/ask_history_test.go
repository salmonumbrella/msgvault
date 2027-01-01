package directorytest

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store/askhistory"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestAskHistoryRepeat(t *testing.T) {
	ctx := t.Context()
	history := askhistory.New(storetest.New(t).Store.Core())
	now := time.Now().UTC().Truncate(time.Second)
	first, err := history.Save(ctx, "Who in São Paulo?", 1, now)
	require.NoError(t, err)
	_, err = history.Pin(ctx, first.ID, true)
	require.NoError(t, err)
	const latest = "WHO in sao   paulo?"
	later := now.Add(time.Minute)
	_, err = history.Save(ctx, latest, 3, later)
	require.NoError(t, err)
	entries, err := history.List(ctx)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	entry := entries[0]
	assert.Equal(t, first.ID, entry.ID)
	assert.Equal(t, latest, entry.Question)
	assert.Equal(t, 3, entry.ResultCount)
	assert.Equal(t, int64(2), entry.RunCount)
	assert.True(t, entry.Pinned)
	assert.True(t, later.Equal(entry.LastRunAt))
}

func TestAskHistoryOrder(t *testing.T) {
	ctx := t.Context()
	history := askhistory.New(storetest.New(t).Store.Core())
	now := time.Now()
	var saved []askhistory.AskHistoryEntry
	for i, q := range []string{"Lisbon", "Tokyo", "Lima", "Oslo"} {
		entry, err := history.Save(ctx, q, 0, now.Add(time.Duration(i)*time.Second))
		require.NoError(t, err)
		if i < 2 {
			entry, err = history.Pin(ctx, entry.ID, true)
			require.NoError(t, err)
		}
		saved = append(saved, entry)
	}
	entries, err := history.List(ctx)
	require.NoError(t, err)
	assert.Equal(t, []askhistory.AskHistoryEntry{saved[1], saved[0], saved[3], saved[2]}, entries)
}

func TestAskHistoryLimit(t *testing.T) {
	ctx := t.Context()
	st := storetest.New(t).Store
	history := askhistory.New(st.Core())
	now := time.Now().UTC().Truncate(time.Second)
	oldest, err := history.Save(ctx, "Lisbon", 1, now)
	require.NoError(t, err)
	_, err = history.Pin(ctx, oldest.ID, true)
	require.NoError(t, err)
	_, err = st.Core().ExecContext(ctx, `WITH RECURSIVE seed(n) AS (
 SELECT 1 UNION ALL SELECT n+1 FROM seed WHERE n < 500
 ) INSERT INTO ask_history (question_key,question,result_count,last_run_at)
 SELECT CAST(n AS TEXT),CAST(n AS TEXT),0,? FROM seed ORDER BY seed.n`, now.Add(time.Second))
	require.NoError(t, err)
	_, err = history.Save(ctx, "Tokyo", 0, now.Add(time.Minute))
	require.NoError(t, err)
	entries, err := history.List(ctx)
	require.NoError(t, err)
	require.Len(t, entries, 501)
	assert.Equal(t, oldest.ID, entries[0].ID)
	assert.Equal(t, "Tokyo", entries[1].Question)
	assert.Equal(t, "2", entries[500].Question)
	_, err = history.Pin(ctx, oldest.ID, false)
	require.NoError(t, err)
	entries, err = history.List(ctx)
	require.NoError(t, err)
	require.Len(t, entries, 500)
	assert.Equal(t, "2", entries[499].Question)
}

func TestAskHistoryMissingID(t *testing.T) {
	history := askhistory.New(storetest.New(t).Store.Core())
	_, err := history.Pin(t.Context(), 1, true)
	require.ErrorIs(t, err, sql.ErrNoRows)
	require.ErrorIs(t, history.Delete(t.Context(), 1), sql.ErrNoRows)
}
