package loops_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/conversationpolicy"
	"go.kenn.io/msgvault/internal/fbmessenger"
	"go.kenn.io/msgvault/internal/loops"
	"go.kenn.io/msgvault/internal/peoplesweep"
	"go.kenn.io/msgvault/internal/store"
)

func (s *promiseSweep) chat(kind, body string, age time.Duration) int64 {
	t := s.t
	t.Helper()
	st := s.f.Store
	src, err := st.GetOrCreateSourceContext(t.Context(), "telegram", me)
	require.NoError(t, err)
	c, err := st.EnsureConversationWithType(src.ID, kind, kind, "Plans")
	require.NoError(t, err)
	id, err := st.PersistMessageContext(t.Context(), &store.MessagePersistData{
		Message: &store.Message{
			SourceID: src.ID, ConversationID: c, MessageType: "telegram", SourceMessageID: body,
			SenderID: sql.NullInt64{Int64: s.f.EnsureParticipant(alex, "", "example.test"), Valid: true},
			SentAt:   sql.NullTime{Time: ago(age), Valid: true},
		},
		BodyText: sql.NullString{String: body, Valid: true}})
	require.NoError(t, err)
	return id
}

func newObservationSweep(t *testing.T) (*promiseSweep, int64) {
	t.Helper()
	s := newPromiseSweep(t)
	person := s.track(alex)
	s.worker.Config.Commitments.Enabled = false
	s.worker.Config.Observations.Enabled = true
	s.worker.Observations = s.f.Store
	return s, person
}

func TestSweepObservations(t *testing.T) {
	s, person := newObservationSweep(t)
	first := s.chat("direct_chat", "I never check email on weekends\nI'm training for my first marathon", 3*day)
	last := s.chat("group_chat", "please call me Vee from now on\nI have diabetes", day)
	assert.Empty(t, s.run())
	grantObservations(t, s)
	assert.ElementsMatch(t, []int64{first, last}, s.run())
	assert.Empty(t, s.run())
	rows, err := s.f.Store.PersonObservations(t.Context(), person, false)
	require.NoError(t, err)
	require.Len(t, rows, 3)
	assert.Equal(t, last, rows[0].MessageID)
	assert.True(t, rows[0].Instruction)
	assert.Equal(t, "please call me Vee from now on", rows[0].Quote)
	assert.Equal(t, "I never check email on weekends", rows[1].Quote)
	assert.Equal(t, "I'm training for my first marathon", rows[2].Quote)
	rows, err = s.f.Store.PersonObservations(t.Context(), person, true)
	require.NoError(t, err)
	require.Len(t, rows, 4)
	assert.True(t, rows[1].Sensitive)
}

func grantObservations(t *testing.T, s *promiseSweep) string {
	t.Helper()
	profile, err := s.worker.Config.Profile()
	require.NoError(t, err)
	_, _, err = s.f.Store.GrantPersonObservationConsent(t.Context(), profile.Fingerprint, "owner")
	require.NoError(t, err)

	return profile.Fingerprint
}

func (s *promiseSweep) observations(id int64) []store.PersonObservation {
	s.t.Helper()
	rows, err := s.f.Store.PersonObservations(s.t.Context(), id, false)
	require.NoError(s.t, err)
	return rows
}

func (s *promiseSweep) update(query string, args ...any) {
	s.t.Helper()
	_, err := s.f.Store.DB().ExecContext(s.t.Context(), s.f.Store.Rebind(query), args...)
	require.NoError(s.t, err)
}

func TestObservationExclusions(t *testing.T) {
	s, person := newObservationSweep(t)
	grantObservations(t, s)
	s.email(alex, []string{me}, "I like tea", ago(day))
	s.chat("channel", "I like sports", day)
	mine := s.chat("direct_chat", "I like swimming", day)
	s.update("UPDATE messages SET is_from_me=TRUE WHERE id=?", mine)
	bob := s.chat("group_chat", "Alice likes running", day)
	s.update("UPDATE messages SET sender_id=? WHERE id=?", s.f.EnsureParticipant("bob@example.test", "", "example.test"), bob)
	meeting := s.chat("group_chat", "I like singing", day)
	s.update("UPDATE messages SET message_type='meeting_transcript' WHERE id=?", meeting)
	forward := s.chat("direct_chat", "I like cooking", day)
	s.update(`UPDATE messages SET metadata='{"forwarded_from":"Channel"}' WHERE id=?`, forward)
	id := s.chat("group_chat", "I like walking\n> quoted history", day)
	assert.Equal(t, []int64{id}, s.run())
	rows := s.observations(person)
	require.Len(t, rows, 1)
	assert.Equal(t, "I like walking", rows[0].Quote)
}

func TestObservationInstagramShare(t *testing.T) {
	s, person := newObservationSweep(t)
	grantObservations(t, s)
	root := t.TempDir()
	dir := filepath.Join(root, "your_instagram_activity/messages/inbox/alex_1")
	require.NoError(t, os.MkdirAll(dir, 0700))
	thread := fmt.Sprintf(`{
		"participants":[{"name":"Nova"},{"name":"Alex"}],"title":"Alex","thread_path":"inbox/alex_1",
		"messages":[
			{"sender_name":"Alex","timestamp_ms":%d,"content":"Look at this",
			 "share":{"link":"https://example.test/post","share_text":"I am training for my first marathon"}},
			{"sender_name":"Alex","timestamp_ms":%d,"content":"I like walking"}
		]}`, ago(day).UnixMilli(), ago(2*day).UnixMilli())
	require.NoError(t, os.WriteFile(filepath.Join(dir, "message_1.json"), []byte(thread), 0600))
	st := s.f.Store
	summary, err := fbmessenger.ImportInstagram(t.Context(), st, fbmessenger.InstagramImportOptions{
		RootDir: root, Account: "orbit", SelfName: "Nova",
	})
	require.NoError(t, err)
	require.EqualValues(t, 2, summary.MessagesAdded)
	var sender int64
	require.NoError(t, st.DB().QueryRowContext(t.Context(), "SELECT sender_id FROM messages LIMIT 1").Scan(&sender))
	_, err = st.LinkParticipants(sender, s.f.EnsureParticipant(alex, "", "example.test"))
	require.NoError(t, err)

	s.run()
	rows := s.observations(person)
	require.Len(t, rows, 1)
	assert.Equal(t, "I like walking", rows[0].Quote)
}

func TestObservationRevocation(t *testing.T) {
	s, person := newObservationSweep(t)
	fp := grantObservations(t, s)
	s.worker.Config.Observations.MaxItems = 1
	s.chat("direct_chat", "I walk", day)
	s.chat("direct_chat", "I run", 2*day)
	s.model.before = func() {
		_, err := s.f.Store.RevokePersonObservationConsent(t.Context(), fp, "owner")
		require.NoError(t, err)
	}
	_, err := s.worker.Run(t.Context(), peoplesweep.RunRequest{Kind: peoplesweep.RunScheduled, Mode: peoplesweep.RunIncremental})
	require.ErrorIs(t, err, peoplesweep.ErrPersonSweepConsentRevoked)
	assert.Equal(t, 1, s.model.calls)
	assert.Empty(t, s.observations(person))
	grantObservations(t, s)
	_, err = s.f.Store.RevokePersonInferenceConsent(t.Context(), fp, "owner")
	require.NoError(t, err)
	active, err := s.f.Store.HasActivePersonObservationConsent(t.Context(), fp)
	require.NoError(t, err)
	assert.False(t, active)
}

func TestObservationOldEditAndVisibility(t *testing.T) {
	s, person := newObservationSweep(t)
	grantObservations(t, s)
	id := s.chat("group_chat", "I walk", day)
	assert.Equal(t, []int64{id}, s.run())
	s.worker.Clock = func() time.Time { return now.Add(399 * day) }
	s.update("UPDATE message_bodies SET body_text='I run' WHERE message_id=?", id)
	assert.Empty(t, s.observations(person))
	assert.Equal(t, []int64{id}, s.run())
	rows := s.observations(person)
	require.Len(t, rows, 1)
	assert.Equal(t, "I run", rows[0].Quote)
	src, err := s.f.Store.GetOrCreateSourceContext(t.Context(), "telegram", me)
	require.NoError(t, err)
	require.NoError(t, s.f.Store.SetConversationPolicyOverride(t.Context(), src.ID, "group_chat", conversationpolicy.Cold))
	assert.Empty(t, s.observations(person))
	require.NoError(t, s.f.Store.SetConversationPolicyOverride(t.Context(), src.ID, "group_chat", conversationpolicy.Full))
	require.Len(t, s.observations(person), 1)
	s.update("UPDATE messages SET deleted_from_source_at=CURRENT_TIMESTAMP WHERE id=?", id)
	assert.Empty(t, s.observations(person))
	s.update("UPDATE messages SET deleted_from_source_at=NULL,deleted_at=CURRENT_TIMESTAMP WHERE id=?", id)
	assert.Empty(t, s.observations(person))
}

func TestObservationDuplicateAfterRevocation(t *testing.T) {
	s, person := newObservationSweep(t)
	fp := grantObservations(t, s)
	drop := s.chat("direct_chat", "I run", day)
	require.Equal(t, []int64{drop}, s.run())
	_, err := s.f.Store.RevokePersonObservationConsent(t.Context(), fp, "owner")
	require.NoError(t, err)
	keep := s.chat("direct_chat", "I run.", day)
	s.update("INSERT INTO message_observations(message_id, observations) VALUES (?, '[]')", keep)
	_, err = s.f.Store.MergeDuplicates(t.Context(), keep, []int64{drop}, "observations")
	require.NoError(t, err)
	rows := s.observations(person)
	require.Len(t, rows, 1)
	assert.Equal(t, keep, rows[0].MessageID)
	assert.Equal(t, "I run", rows[0].Quote)
}

func TestObservationOwnerAccount(t *testing.T) {
	s, person := newObservationSweep(t)
	grantObservations(t, s)
	first := s.chat("direct_chat", "I run", day)
	s.chat("direct_chat", "I walk", day)
	s.update("UPDATE sources SET source_type='google_chat' WHERE source_type='telegram'")
	s.update("UPDATE messages SET message_type='google_chat' WHERE message_type='telegram'")
	s.update(`INSERT INTO message_observations(message_id, observations) VALUES (?, '[{"quote":"I run"}]')`, first)
	require.NoError(t, s.f.Store.AddAccountIdentity(s.f.Source.ID, alex, "manual"))
	assert.Empty(t, s.run())
	assert.Empty(t, s.observations(person))
}

type countingReservations struct {
	peoplesweep.CommitmentStore

	attempts int
}

func (r *countingReservations) ReserveCommitmentBudget(ctx context.Context, reservation peoplesweep.CommitmentReservation) error {
	r.attempts++
	return r.CommitmentStore.ReserveCommitmentBudget(ctx, reservation)
}

func TestObservationBudget(t *testing.T) {
	s, _ := newObservationSweep(t)
	grantObservations(t, s)
	s.worker.Config.Commitments.Enabled = true
	s.worker.Config.Budgets.MaxRequestsPerPerson = 1
	mail := s.email(alex, []string{me}, "I'll call.", ago(day))
	chat := s.chat("group_chat", "I run", day)
	other := s.chat("group_chat", "I walk", day)
	counter := &countingReservations{CommitmentStore: s.worker.Commitments}
	s.worker.Commitments = counter
	assert.Equal(t, []int64{mail}, s.run())
	assert.Equal(t, 2, counter.attempts)
	assert.ElementsMatch(t, []int64{chat, other}, s.run())
}

func TestObservationIdentityChanges(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	s, from := newObservationSweep(t)
	grantObservations(t, s)
	into := s.track("other@example.test")
	id := s.chat("group_chat", "I walk", day)
	assert.Equal([]int64{id}, s.run())
	survivor, err := s.f.Store.GetPerson(into)
	require.NoError(err)
	absorbed, err := s.f.Store.GetPerson(from)
	require.NoError(err)
	merged, err := s.f.Store.MergePersonsContext(t.Context(), store.PersonMergeRequest{
		SurvivorID: into, AbsorbedID: from, ExpectedSurvivorRevision: survivor.Revision,
		ExpectedAbsorbedRevision: absorbed.Revision, IdempotencyKey: "merge", Actor: "test",
	})
	require.NoError(err)
	assert.Empty(s.run(), "a different person is no reason to read again")
	assert.Len(s.observations(into), 1)

	split, err := s.f.Store.SplitPersonMergeContext(t.Context(), store.PersonSplitRequest{
		SourcePersonID: into, MergeID: merged.Merge.ID,
		ParticipantIDs: []int64{s.f.EnsureParticipant(alex, "", "example.test")}, ExpectedSourceRevision: merged.Person.Revision,
		IdempotencyKey: "split", Actor: "test",
	})
	require.NoError(err)
	assert.Empty(s.observations(into))
	assert.Len(s.observations(split.NewPerson.ID), 1)
	s.update("UPDATE person_participants SET person_id=? WHERE person_id=?", into, split.NewPerson.ID)
	assert.Empty(s.observations(split.NewPerson.ID))
	assert.Len(s.observations(into), 1)
}

func TestObservationAfterFailedPromises(t *testing.T) {
	s, person := newObservationSweep(t)
	grantObservations(t, s)
	s.worker.Config.Commitments.Enabled = true
	mail := s.email(alex, []string{me}, "I'll do the task.", ago(day))
	s.model.broken = "task"
	chat := s.chat("group_chat", "I walk", day)
	_, err := s.worker.Run(t.Context(), peoplesweep.RunRequest{Kind: peoplesweep.RunScheduled, Mode: peoplesweep.RunIncremental})
	require.ErrorIs(t, err, peoplesweep.ErrInvalidStructuredOutput)
	assert.Equal(t, []int64{mail, chat}, s.model.sent)
	assert.Len(t, s.observations(person), 1)
}

func TestObservationFromRecipientAndEmptyRead(t *testing.T) {
	s, person := newObservationSweep(t)
	grantObservations(t, s)
	id := s.chat("direct_chat", "I walk", day)
	s.update("INSERT INTO message_recipients(message_id,participant_id,recipient_type) SELECT id,sender_id,'from' FROM messages WHERE id=?", id)
	s.update("UPDATE messages SET sender_id=NULL WHERE id=?", id)
	empty := s.chat("direct_chat", "> quoted history", day)
	assert.Equal(t, []int64{id}, s.run())
	unread, err := s.f.Store.UnreadObservations(t.Context(), now.Add(-365*day))
	require.NoError(t, err)
	assert.Empty(t, unread[person])
	rows := s.observations(person)
	require.Len(t, rows, 1)
	assert.Equal(t, id, rows[0].MessageID)
	assert.Empty(t, s.run())
	s.update("UPDATE message_bodies SET body_text='I run' WHERE message_id=?", empty)
	assert.Equal(t, []int64{empty}, s.run())
}

type failedSettlement struct{ loops.CommitmentReader }

var errSettlement = errors.New("settlement failed")

func (failedSettlement) SettleCommitmentBudget(context.Context, string, peoplesweep.Usage, peoplesweep.Usage) error {
	return errSettlement
}

func TestObservationBudgetAfterFailedSettlement(t *testing.T) {
	s, _ := newObservationSweep(t)
	grantObservations(t, s)
	s.worker.Config.Commitments.Enabled = true
	s.worker.Config.Budgets.MaxRequestsPerPerson = 1
	s.worker.Commitments = failedSettlement{loops.CommitmentReader{Store: s.f.Store}}
	mail := s.email(alex, []string{me}, "I'll do the task.", ago(day))
	s.chat("group_chat", "I walk", day)
	_, err := s.worker.Run(t.Context(), peoplesweep.RunRequest{Kind: peoplesweep.RunScheduled, Mode: peoplesweep.RunIncremental})
	require.ErrorIs(t, err, errSettlement)
	assert.Equal(t, []int64{mail}, s.model.sent)
}

func TestObservationHalvesAfterPromise(t *testing.T) {
	s, _ := newObservationSweep(t)
	grantObservations(t, s)
	s.worker.Config.Commitments.Enabled = true
	s.worker.Config.Budgets.MaxInputTokensPerPerson = 1600
	mail := s.email(alex, []string{me}, "I'll call.", ago(day))
	s.chat("group_chat", "I like "+strings.Repeat("details ", 500), day)
	chat := s.chat("group_chat", "I run", 2*day)
	assert.Equal(t, []int64{mail, chat}, s.run())
}
