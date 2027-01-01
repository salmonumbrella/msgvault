package directorytest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/operations"
	"go.kenn.io/msgvault/internal/peoplesweep"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/operationlog"
	"go.kenn.io/msgvault/internal/store/sweep"
	"go.kenn.io/msgvault/internal/testutil/brieftest"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

const captureText = "Met at a wedding. Birthday May 14. Call next Tuesday. Every 90 days. Friend Rowan. Loves tea."

type noteFixture struct {
	st                   *store.Store
	worker               peoplesweep.Worker
	person, entry, other int64
	calls                atomic.Int32
}

func newNoteFixture(t *testing.T, respond func(int) string) *noteFixture {
	t.Helper()
	ctx := t.Context()
	st := storetest.New(t).Store
	chat := brieftest.NewChat(t, st)
	chat.InsertMessage(t, "private", "chat", chat.AliceID, brieftest.SweepBudgetNow())
	note, err := st.CreateDailyNoteEntryContext(ctx, store.DailyNoteEntryInput{LocalDate: "2026-10-13", Body: captureText, PersonIDs: []int64{chat.AlicePersonID}})
	require.NoError(t, err)
	f := &noteFixture{st: st, person: chat.AlicePersonID, other: chat.BobPersonID, entry: note.ID}
	snapshot, err := st.ReadNoteSnapshot(ctx, f.person, f.entry)
	require.NoError(t, err)
	keys := map[string]string{}
	for _, target := range snapshot.Input.Catalog.Targets {
		keys[target.Slug] = target.Key
	}
	require.NotEmpty(t, keys[store.AttributeSlugHowWeMet])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(f.calls.Add(1))
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		if n == 1 {
			assert.Contains(t, string(body), captureText)
		}
		assert.NotContains(t, string(body), "Synthetic subject")
		assert.NotContains(t, string(body), "person_sweep")
		answer := respond(n)
		if answer == "error" {
			http.Error(w, "failed", http.StatusBadGateway)
			return
		}
		answer = strings.ReplaceAll(answer, "HOW", keys[store.AttributeSlugHowWeMet])
		answer = strings.ReplaceAll(answer, "FOOD", keys[store.AttributeSlugFavoritesFood])
		w.Header().Set("Content-Type", "application/json")
		_, err = fmt.Fprintf(w, `{"model":"example","choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":5,"total_tokens":16}}`, answer)
		assert.NoError(t, err)
	}))
	t.Cleanup(server.Close)
	cfg := peoplesweep.Config{Enabled: true, Provider: peoplesweep.ProviderSelection{Name: "local"}, Providers: map[string]peoplesweep.ProviderConfig{"local": {
		Protocol: peoplesweep.ProtocolOpenAIChat, Endpoint: server.URL + "/v1", Model: "example", Auth: peoplesweep.AuthNone, Credential: peoplesweep.CredentialNone,
		OutputMode: peoplesweep.OutputModeNativeJSONSchema, TokenLimitParameter: "max_completion_tokens", RetentionPosture: "zero_retention", TrainingPosture: "no_training",
		AllowedSources: []peoplesweep.SourceClass{peoplesweep.SourceAuthoredNote}, AllowSensitive: true, SourceSince: "2025-01-01", RequestTimeout: time.Minute,
	}}}
	cfg.ApplyDefaults()
	profile, err := cfg.Profile()
	require.NoError(t, err)
	_, err = st.EnsurePersonInferenceProfile(ctx, profile)
	require.NoError(t, err)
	require.NoError(t, st.RecordPersonInferenceCheck(ctx, store.PersonInferenceCheck{ProfileFingerprint: profile.Fingerprint, CheckedAt: brieftest.SweepBudgetNow(), DriverVersion: profile.DriverVersion, OutputMode: profile.OutputMode, ModelVersion: "example", ProviderRequestID: "test-check"}))
	_, _, err = st.GrantPersonInferenceConsent(ctx, profile.Fingerprint, "test-owner")
	require.NoError(t, err)
	registry, err := peoplesweep.NewDriverRegistry(server.Client(), nil, nil)
	require.NoError(t, err)
	runner, err := peoplesweep.NewRunner(cfg, st, registry, peoplesweep.NewCredentialResolver(nil, nil))
	require.NoError(t, err)
	f.worker = peoplesweep.Worker{Config: cfg, Runner: runner, Store: sweep.New(st), Clock: brieftest.SweepBudgetNow, NewID: brieftest.RunIDs("note")}
	return f
}

// Use the closed provider schema, including null for every unused property.
func noteAnswer(items ...string) string {
	var out []map[string]any
	for _, raw := range items {
		item := map[string]any{"target_key": nil, "value": nil, "date_kind": nil, "date_label": nil, "year": nil, "month": nil, "day": nil, "days": nil}
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			panic(err)
		}
		out = append(out, item)
	}
	data, err := json.Marshal(map[string]any{"items": out})
	if err != nil {
		panic(err)
	}
	return string(data)
}

const (
	how       = `{"kind":"attribute","quote":"Met at a wedding","target_key":"HOW","value":"Wedding"}`
	food      = `{"kind":"attribute","quote":"Loves tea","target_key":"FOOD","value":"Tea"}`
	birthday  = `{"kind":"date","quote":"Birthday May 14","date_kind":"birthday","month":5,"day":14}`
	friend    = `{"kind":"category","quote":"Friend","value":"Friend"}`
	mention   = `{"kind":"mention","quote":"Rowan","value":"Rowan"}`
	frequency = `{"kind":"contact_frequency","quote":"Every 90 days","days":90}`
	reminder  = `{"kind":"reminder","quote":"Call next Tuesday"}`
)

func (f *noteFixture) capture(t *testing.T) *store.NoteCapture {
	t.Helper()
	id, err := f.worker.CaptureNote(t.Context(), f.st, f.person, f.entry)
	require.NoError(t, err)
	c, err := f.st.GetNoteCaptureContext(t.Context(), id)
	require.NoError(t, err)
	return c
}
func (f *noteFixture) decide(t *testing.T, id int64, decisions ...store.NoteCaptureDecision) *store.NoteCapture {
	t.Helper()
	c, err := f.st.DecideNoteCaptureContext(t.Context(), id, decisions)
	require.NoError(t, err)
	return c
}

func TestNoteCaptureReview(t *testing.T) {
	ctx := t.Context()
	f := newNoteFixture(t, func(n int) string {
		if n == 1 {
			return `{"wrong":true}`
		}
		return noteAnswer(mention, how, food, frequency, birthday, friend, reminder, `{"kind":"category","quote":"absent","value":"Drop"}`)
	})
	old, err := f.st.AddPersonDateContext(ctx, f.person, store.PersonDateInput{DateKind: store.PersonDateBirthday, Date: store.PartialDate{Month: new(5), Day: new(15)}, OriginalValue: "May 15", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser}})
	require.NoError(t, err)
	first := f.capture(t)
	assert.Equal(t, int32(2), f.calls.Load())
	require.Len(t, first.Items, 7)
	assert.Equal(t, 1, first.DroppedCount)
	assert.Equal(t, "--05-15", first.Items[4].CurrentValue)
	assert.Equal(t, "proposed", first.Status)
	var calls, requests int
	require.NoError(t, f.st.DB().QueryRowContext(ctx, `SELECT COUNT(*),SUM(actual_requests) FROM person_sweep_batches WHERE status='succeeded' AND purpose IN ('note_capture','note_capture_repair')`).Scan(&calls, &requests))
	assert.Equal(t, 2, calls)
	assert.Equal(t, 2, requests)
	accepts := make([]store.NoteCaptureDecision, 7)
	for i := range accepts {
		accepts[i] = store.NoteCaptureDecision{ItemID: int64(i + 1), Accept: true}
	}
	_, err = f.st.DecideNoteCaptureContext(ctx, first.ID, []store.NoteCaptureDecision{accepts[1], accepts[0]})
	require.ErrorIs(t, err, store.ErrNoteCaptureDecision)
	accepts[0].PersonID = new(int64(999))
	_, err = f.st.DecideNoteCaptureContext(ctx, first.ID, []store.NoteCaptureDecision{accepts[1], accepts[0]})
	require.ErrorIs(t, err, store.ErrPersonNotFound)
	accepts[0].PersonID = &f.other
	linked := f.decide(t, first.ID, accepts[0])
	assert.Equal(t, "proposed", linked.Status)
	assert.Equal(t, "pending", linked.Items[1].Decision)
	other := f.capture(t)
	done := f.decide(t, first.ID, accepts...)
	assert.Equal(t, "reviewed", done.Status)
	require.NotNil(t, done.ReviewedAt)
	for _, item := range done.Items {
		assert.Equal(t, "saved", item.Outcome, item.Proposal.Kind)
		assert.NotEmpty(t, item.AppliedRef)
	}
	assert.Equal(t, done, f.decide(t, first.ID, accepts...))
	for _, item := range f.decide(t, other.ID, accepts...).Items {
		assert.Equal(t, "already_present", item.Outcome, item.Proposal.Kind)
	}
	values, err := f.st.ListPersonAttributeValuesContext(ctx, f.person, store.PersonAttributeQuery{})
	require.NoError(t, err)
	require.Len(t, values, 3)
	for _, v := range values {
		assert.Equal(t, store.ProvenanceUser, v.Source)
		assert.Equal(t, new(fmt.Sprintf("daily_note_entry:%d", f.entry)), v.SourceRef)
		assert.Equal(t, new("note-capture"), v.Actor)
	}
	reminders, err := f.st.ListPersonRemindersContext(ctx, store.PersonReminderFilter{PersonID: f.person})
	require.NoError(t, err)
	require.Len(t, reminders, 1)
	assert.Equal(t, &f.entry, reminders[0].SourceEntryID)
	assert.Equal(t, "2026-10-20", reminders[0].DueDate)
	profile, err := f.st.GetPersonProfileContext(ctx, f.person)
	require.NoError(t, err)
	require.Len(t, profile.Dates, 1)
	assert.Equal(t, "May 14", profile.Dates[0].OriginalValue)
	assert.Equal(t, "Birthday May 14", done.Items[4].Proposal.Quote)
	var retired bool
	require.NoError(t, f.st.DB().QueryRowContext(ctx, f.st.Rebind("SELECT superseded_at IS NOT NULL FROM person_dates WHERE id=?"), old.Envelope.ID).Scan(&retired))
	assert.True(t, retired)
	require.NoError(t, f.st.DeleteDailyNoteEntryContext(ctx, f.entry))
	_, err = f.st.GetNoteCaptureContext(ctx, first.ID)
	assert.ErrorIs(t, err, store.ErrNoteCaptureNotFound)
}

func TestNoteCaptureStale(t *testing.T) {
	ctx := t.Context()
	f := newNoteFixture(t, func(int) string { return noteAnswer(how, friend) })
	for _, updates := range [][]store.DailyNoteEntryUpdate{
		{{Body: new("New text")}, {Body: new(captureText)}},
		{{PersonIDs: []int64{f.other}}, {PersonIDs: []int64{f.person}}},
		{{Kind: new("meeting")}},
	} {
		c := f.capture(t)
		for _, u := range updates {
			_, err := f.st.UpdateDailyNoteEntryContext(ctx, f.entry, u)
			require.NoError(t, err)
		}
		rows, err := f.st.ListPersonNoteCapturesContext(ctx, f.person, "stale", 10)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		done := f.decide(t, c.ID, store.NoteCaptureDecision{ItemID: 1, Accept: true}, store.NoteCaptureDecision{ItemID: 2})
		assert.Equal(t, "changed_since_capture", done.Items[0].Outcome)
		assert.Equal(t, "rejected", done.Items[1].Decision)
	}
}

func TestNoteCaptureChangedValue(t *testing.T) {
	ctx := t.Context()
	f := newNoteFixture(t, func(int) string { return noteAnswer(how, birthday, frequency) })
	c := f.capture(t)
	_, err := f.st.SetPersonAttributeValueContext(ctx, store.PersonAttributeValueInput{PersonID: f.person, DefinitionSlug: store.AttributeSlugHowWeMet, Source: store.ProvenanceUser, Value: store.AttributeValue{Type: store.AttributeValueText, Text: new("At work")}})
	require.NoError(t, err)
	_, err = f.st.AddPersonDateContext(ctx, f.person, store.PersonDateInput{DateKind: store.PersonDateBirthday, Date: store.PartialDate{Month: new(8), Day: new(3)}, OriginalValue: "Aug 3", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser}})
	require.NoError(t, err)
	edited := c.Items[2].Proposal
	edited.Days = 4000
	decisions := []store.NoteCaptureDecision{{ItemID: 1, Accept: true}, {ItemID: 2, Accept: true}, {ItemID: 3, Accept: true, Proposal: &edited}}
	_, err = f.st.DecideNoteCaptureContext(ctx, c.ID, decisions)
	require.ErrorIs(t, err, store.ErrNoteCaptureDecision)
	done := f.decide(t, c.ID, decisions[:2]...)
	assert.Equal(t, "changed_since_capture", done.Items[0].Outcome)
	assert.Equal(t, "changed_since_capture", done.Items[1].Outcome)
	assert.Equal(t, "pending", done.Items[2].Decision)
}

func TestNoteCaptureConcurrentAcceptAndRollback(t *testing.T) {
	f := newNoteFixture(t, func(int) string { return noteAnswer(friend) })
	c := f.capture(t)
	ctx := t.Context()
	_, err := f.st.DB().ExecContext(ctx, "ALTER TABLE person_note_capture_items RENAME COLUMN decided_at TO hidden_time")
	require.NoError(t, err)
	d := []store.NoteCaptureDecision{{ItemID: 1, Accept: true}}
	_, err = f.st.DecideNoteCaptureContext(ctx, c.ID, d)
	require.Error(t, err)
	_, err = f.st.DB().ExecContext(ctx, "ALTER TABLE person_note_capture_items RENAME COLUMN hidden_time TO decided_at")
	require.NoError(t, err)
	pending, err := f.st.GetNoteCaptureContext(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, "pending", pending.Items[0].Decision)
	var wg sync.WaitGroup
	var refs [2]string
	for i := range refs {
		wg.Go(func() {
			result, err := f.st.DecideNoteCaptureContext(ctx, c.ID, d)
			if assert.NoError(t, err) {
				assert.Equal(t, "saved", result.Items[0].Outcome)
				refs[i] = result.Items[0].AppliedRef
			}
		})
	}
	wg.Wait()
	assert.NotEmpty(t, refs[0])
	assert.Equal(t, refs[0], refs[1])
}

func TestNoteCaptureMergeSplit(t *testing.T) {
	ctx := t.Context()
	f := newNoteFixture(t, func(int) string { return noteAnswer(friend) })
	c := f.capture(t)
	st := f.st
	survivor, err := st.GetPersonContext(ctx, f.other)
	require.NoError(t, err)
	absorbed, err := st.GetPersonContext(ctx, f.person)
	require.NoError(t, err)
	var participant int64
	require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind("SELECT participant_id FROM person_participants WHERE person_id=?"), f.person).Scan(&participant))
	merged, err := st.MergePersonsContext(ctx, store.PersonMergeRequest{SurvivorID: f.other, AbsorbedID: f.person,
		ExpectedSurvivorRevision: survivor.Revision, ExpectedAbsorbedRevision: absorbed.Revision, IdempotencyKey: "merge-capture", Actor: "owner"})
	require.NoError(t, err)
	check := func(id int64) {
		t.Helper()
		got, err := st.GetNoteCaptureContext(ctx, c.ID)
		require.NoError(t, err)
		assert.Equal(t, id, got.PersonID)
		assert.Equal(t, "stale", got.Status)
	}
	check(f.other)
	split, err := st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{SourcePersonID: f.other, MergeID: merged.Merge.ID, ParticipantIDs: []int64{participant}, ExpectedSourceRevision: merged.Person.Revision, IdempotencyKey: "split-capture", Actor: "owner"})
	require.NoError(t, err)
	check(split.NewPerson.ID)
}

func TestNoteCaptureFailedCallCharged(t *testing.T) {
	f := newNoteFixture(t, func(int) string { return "error" })
	ctx := t.Context()
	id, err := f.worker.CaptureNote(ctx, f.st, f.person, f.entry)
	require.ErrorIs(t, err, peoplesweep.ErrNoteCaptureProviderFailed)
	failed, err := f.st.GetNoteCaptureContext(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "failed", failed.Status)
	assert.NotEmpty(t, failed.FailureClass)
	var spent int
	require.NoError(t, f.st.DB().QueryRowContext(ctx, "SELECT actual_requests FROM person_sweep_runs WHERE status='failed'").Scan(&spent))
	assert.Equal(t, 1, spent)
}

func TestNoteCaptureDeletedDuringCall(t *testing.T) {
	deleted := make(chan error, 1)
	var f *noteFixture
	f = newNoteFixture(t, func(int) string {
		deleted <- f.st.DeleteDailyNoteEntryContext(t.Context(), f.entry)
		return noteAnswer(friend)
	})
	_, err := f.worker.CaptureNote(t.Context(), f.st, f.person, f.entry)
	require.ErrorIs(t, err, store.ErrNoteCaptureNotFound)
	require.NoError(t, <-deleted)
	var spent int
	require.NoError(t, f.st.DB().QueryRowContext(t.Context(), "SELECT actual_requests FROM person_sweep_runs WHERE status='failed'").Scan(&spent))
	assert.Equal(t, 1, spent)
}

func TestNoteCaptureDuringEdit(t *testing.T) {
	edited := make(chan error, 1)
	ctx := t.Context()
	var f *noteFixture
	f = newNoteFixture(t, func(int) string {
		_, err := f.st.UpdateDailyNoteEntryContext(ctx, f.entry, store.DailyNoteEntryUpdate{Body: new("Changed while waiting")})
		edited <- err
		return noteAnswer(friend)
	})
	c := f.capture(t)
	require.NoError(t, <-edited)
	assert.Equal(t, "stale", c.Status)
	assert.Equal(t, "changed_since_capture", f.decide(t, c.ID, store.NoteCaptureDecision{ItemID: 1, Accept: true}).Items[0].Outcome)
	categories, err := f.st.ListPersonCategoriesContext(ctx, f.person, true)
	require.NoError(t, err)
	assert.Empty(t, categories)
}

func TestNoteCaptureEmptyAndEditedProposal(t *testing.T) {
	ctx := t.Context()
	f := newNoteFixture(t, func(n int) string {
		if n == 1 {
			return noteAnswer(`{"kind":"category","quote":"not present","value":"Tea"}`)
		}
		return noteAnswer(friend)
	})
	_, err := f.worker.CaptureNote(ctx, f.st, f.other, f.entry)
	require.ErrorIs(t, err, peoplesweep.ErrNoteCaptureEntryMismatch)
	assert.Zero(t, f.calls.Load())
	empty := f.capture(t)
	assert.Equal(t, "reviewed", empty.Status)
	assert.Equal(t, 1, empty.DroppedCount)
	assert.Empty(t, empty.Items)
	c := f.capture(t)
	_, err = f.st.UpdateDailyNoteEntryContext(ctx, f.entry, store.DailyNoteEntryUpdate{Body: new(" " + captureText + " "), PersonIDs: []int64{f.person, f.person}})
	require.NoError(t, err)
	edited := c.Items[0].Proposal
	edited.Value = "Close friend"
	decision := store.NoteCaptureDecision{ItemID: 1, Accept: true, Proposal: &edited}
	edited.Quote = "Changed quote"
	_, err = f.st.DecideNoteCaptureContext(ctx, c.ID, []store.NoteCaptureDecision{decision})
	require.ErrorIs(t, err, store.ErrNoteCaptureDecision)
	edited.Quote = "Friend"
	saved := f.decide(t, c.ID, decision)
	assert.Equal(t, "saved", saved.Items[0].Outcome)
	categories, err := f.st.ListPersonCategoriesContext(ctx, f.person, true)
	require.NoError(t, err)
	require.Len(t, categories, 1)
	assert.Equal(t, edited.Value, categories[0].OriginalValue)
	assert.Equal(t, new(fmt.Sprintf("daily_note_entry:%d", f.entry)), categories[0].Envelope.SourceRef)
}

func TestNoteCaptureYearless(t *testing.T) {
	f := newNoteFixture(t, func(int) string {
		return noteAnswer(birthday, `{"kind":"date","quote":"May 14","date_kind":"anniversary","month":5,"day":14}`)
	})
	for _, kind := range []store.PersonDateKind{store.PersonDateBirthday, store.PersonDateAnniversary} {
		_, err := f.st.AddPersonDateContext(t.Context(), f.person, store.PersonDateInput{DateKind: kind, Date: storetest.PartialDate(2000, 5, 14), OriginalValue: "May 14, 2000", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser}})
		require.NoError(t, err)
	}
	done := f.decide(t, f.capture(t).ID, store.NoteCaptureDecision{ItemID: 1, Accept: true}, store.NoteCaptureDecision{ItemID: 2, Accept: true})
	for _, item := range done.Items {
		assert.Equal(t, "already_present", item.Outcome, item.Proposal.DateKind)
	}
	profile, err := f.st.GetPersonProfileContext(t.Context(), f.person)
	require.NoError(t, err)
	require.Len(t, profile.Dates, 2)
	for _, date := range profile.Dates {
		assert.Equal(t, new(2000), date.Date.Year)
	}
}

func TestNoteCaptureRetryMention(t *testing.T) {
	ctx := t.Context()
	f := newNoteFixture(t, func(int) string { return noteAnswer(mention) })
	d := store.NoteCaptureDecision{ItemID: 1, Accept: true, PersonID: &f.other}
	done := f.decide(t, f.capture(t).ID, d)
	survivor, err := f.st.GetPersonContext(ctx, f.person)
	require.NoError(t, err)
	absorbed, err := f.st.GetPersonContext(ctx, f.other)
	require.NoError(t, err)
	_, err = f.st.MergePersonsContext(ctx, store.PersonMergeRequest{SurvivorID: f.person, AbsorbedID: f.other,
		ExpectedSurvivorRevision: survivor.Revision, ExpectedAbsorbedRevision: absorbed.Revision, IdempotencyKey: "merge-mention", Actor: "owner"})
	require.NoError(t, err)
	assert.Equal(t, done.Items, f.decide(t, done.ID, d).Items)
}

func TestNoteCaptureOpenReminder(t *testing.T) {
	f := newNoteFixture(t, func(int) string { return noteAnswer(reminder) })
	d := store.NoteCaptureDecision{ItemID: 1, Accept: true}
	first := f.decide(t, f.capture(t).ID, d)
	note, err := f.st.CreateDailyNoteEntryContext(t.Context(), store.DailyNoteEntryInput{LocalDate: "2026-10-13", Body: "Call next Tuesday", PersonIDs: []int64{f.person}})
	require.NoError(t, err)
	f.entry = note.ID
	second := f.decide(t, f.capture(t).ID, d)
	assert.Equal(t, "already_present", second.Items[0].Outcome)
	assert.Equal(t, first.Items[0].AppliedRef, second.Items[0].AppliedRef)
}

func TestNoteCaptureKeepsValidSiblings(t *testing.T) {
	items := []string{friend,
		`{"kind":"contact_frequency","quote":"Every 90 days","days":0}`,
		`{"kind":"contact_frequency","quote":"Every 90 days","days":3661}`,
	}
	for len(items) <= peoplesweep.NoteCaptureMaxItems {
		items = append(items, friend)
	}
	f := newNoteFixture(t, func(int) string { return noteAnswer(items...) })
	c := f.capture(t)
	assert.Equal(t, 3, c.DroppedCount)
	assert.Len(t, c.Items, peoplesweep.NoteCaptureMaxItems-2)
	assert.Equal(t, int32(1), f.calls.Load())
}

func TestNoteCaptureExcludedFromSweepLane(t *testing.T) {
	f := newNoteFixture(t, func(int) string { return noteAnswer(friend) })
	f.capture(t)
	status, err := operationlog.New(f.st).LaneStatus(t.Context(), operations.KindPersonSweep)
	require.NoError(t, err)
	assert.Nil(t, status.Latest)
	assert.Nil(t, status.LatestSuccessful)
}

func TestNoteCaptureReminderEdits(t *testing.T) {
	ctx := t.Context()
	f := newNoteFixture(t, func(int) string { return noteAnswer(reminder) })
	c := f.capture(t)
	edited := c.Items[0].Proposal
	d := store.NoteCaptureDecision{ItemID: 1, Accept: true, Proposal: &edited}
	edited.DueDate = "2026-02-29"
	_, err := f.st.DecideNoteCaptureContext(ctx, c.ID, []store.NoteCaptureDecision{d})
	require.ErrorIs(t, err, store.ErrNoteCaptureDecision)
	edited.DueDate, edited.Title = "2026-11-03", "  "
	_, err = f.st.DecideNoteCaptureContext(ctx, c.ID, []store.NoteCaptureDecision{d})
	require.ErrorIs(t, err, store.ErrNoteCaptureDecision)
	edited.Title = "Call about photos"
	f.decide(t, c.ID, d)
	rows, err := f.st.ListPersonRemindersContext(ctx, store.PersonReminderFilter{PersonID: f.person})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, edited.Title, rows[0].Title)
	assert.Equal(t, edited.DueDate, rows[0].DueDate)
}

func TestNoteCaptureListAfterLinkedPersonDeletion(t *testing.T) {
	ctx := t.Context()
	f := newNoteFixture(t, func(int) string { return noteAnswer(friend) })
	_, err := f.st.UpdateDailyNoteEntryContext(ctx, f.entry, store.DailyNoteEntryUpdate{PersonIDs: []int64{f.person, f.other}})
	require.NoError(t, err)
	stale := f.capture(t)
	other, err := f.st.GetPersonContext(ctx, f.other)
	require.NoError(t, err)
	require.NoError(t, f.st.DeletePersonContext(ctx, f.other, other.Revision))
	fresh := f.capture(t)
	for status, want := range map[string]int64{"proposed": fresh.ID, "stale": stale.ID} {
		rows, err := f.st.ListPersonNoteCapturesContext(ctx, f.person, status, 1)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, want, rows[0].ID)
		assert.Equal(t, status, rows[0].Status)
	}
}
