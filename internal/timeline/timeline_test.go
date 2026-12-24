package timeline_test

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"fmt"
	"strconv"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/activity"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/gvoice"
	"go.kenn.io/msgvault/internal/loops"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/sourcescope"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/synctechsms"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/storetest"
	"go.kenn.io/msgvault/internal/timeline"
)

func seedTimelineArchive(t *testing.T) (*storetest.Fixture, timeline.Sources, int64, int64, int64, string) {
	t.Helper()
	require := require.New(t)
	f := storetest.New(t)

	owner := f.EnsureParticipant("owner@example.test", "Owner", "example.test")
	alice := f.EnsureParticipant("alice@example.test", "Alice", "example.test")
	aliceTwo := f.EnsureParticipant("alice.two@example.test", "Alice", "example.test")
	alicePerson, _, err := f.Store.CreatePersonFromParticipant(alice)
	require.NoError(err)
	_, _, err = f.Store.CreatePersonFromParticipant(aliceTwo)
	require.NoError(err)
	require.NoError(f.Store.AddAccountIdentity(f.Source.ID, "owner@example.test", "manual"))

	convID, err := f.Store.EnsureConversation(t.Context(), f.Source.ID, "conv-budget", "Q4 Budget")
	require.NoError(err)
	day := time.Date(2026, 10, 22, 14, 0, 0, 0, time.UTC)

	insertEmail := func(key, subject, snippet string, from, to int64, outbound bool, at time.Time) int64 {
		m := f.NewMessage().WithSourceMessageID(key).WithSubject(subject).WithSentAt(at).Build()
		m.ConversationID = convID
		m.IsFromMe = outbound
		m.SenderID = sql.NullInt64{Int64: from, Valid: true}
		m.Snippet = sql.NullString{String: snippet, Valid: true}
		id, err := f.Store.UpsertMessage(m)
		require.NoError(err)
		require.NoError(f.Store.ReplaceMessageRecipients(id, "from", []int64{from}, nil))
		require.NoError(f.Store.ReplaceMessageRecipients(id, "to", []int64{to}, nil))
		return id
	}

	msg1 := insertEmail("tl-1", "Q4 Budget", "Draft attached", alice, owner, false, day)
	msg2 := insertEmail("tl-2", "Re: Q4 Budget", "Looks great", owner, alice, true, day.Add(30*time.Minute))

	// Insert a current (version 1) person brief for Alice.
	const fp64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	var genID int64
	err = f.Store.DB().QueryRowContext(t.Context(), f.Store.Rebind(`
		INSERT INTO person_fact_generations (
			person_id, generation_key, source_cursors_json, program_id, program_version,
			program_fingerprint, catalog_fingerprint, provider, provider_version,
			model, model_version, provider_policy_fingerprint, resolved_at
		) VALUES (?, 'gen-1', '{}', 'p', '1', ?, ?, 'test', '1', 'm', '1', 'pfp', CURRENT_TIMESTAMP)
		RETURNING id`),
		alicePerson.ID, fp64, fp64).Scan(&genID)
	require.NoError(err)
	_, err = f.Store.DB().ExecContext(t.Context(), f.Store.Rebind(`
		INSERT INTO person_briefs (
			person_id, version, generation_id, status, program_id, program_version,
			program_fingerprint, provider, provider_version, model, model_version,
			provider_policy_fingerprint, boundary_json, structured_json, rendered_text,
			renderer_policy, dropped_item_count, generated_at
		) VALUES (?, 1, ?, 'current', 'p', '1', ?, 'test', '1', 'm', '1', 'pfp', '{}', '{}', 'Current Alice brief', 'v1', 0, CURRENT_TIMESTAMP)`),
		alicePerson.ID, genID, fp64)
	require.NoError(err)

	// Insert a daily note linked to Alice on 2026-10-22.
	_, err = f.Store.CreateDailyNoteEntryContext(t.Context(), store.DailyNoteEntryInput{
		LocalDate: "2026-10-22",
		Body:      "Met Alice about Q4 targets",
		Author:    "owner",
		PersonIDs: []int64{alicePerson.ID},
	})
	require.NoError(err)

	// Insert one archived calendar event on the same day with Alice as attendee.
	calSrc, err := f.Store.GetOrCreateSource("gcal", "owner@example.test")
	require.NoError(err)
	require.NoError(f.Store.UpdateSourceSyncConfig(t.Context(), calSrc.ID, `{"calendar_id":"owner@example.test","time_zone":"UTC"}`))
	evtStart := day.Add(2 * time.Hour)
	evtEnd := evtStart.Add(30 * time.Minute)
	rawEvt := `{"id":"evt-budget-sync","status":"confirmed","start":{"dateTime":"` + evtStart.Format(time.RFC3339) + `"},"end":{"dateTime":"` + evtEnd.Format(time.RFC3339) + `"},"attendees":[{"email":"alice@example.test","displayName":"Alice"}]}`
	evtID, err := f.Store.PersistMessage(&store.MessagePersistData{
		Message: &store.Message{
			SourceID:        calSrc.ID,
			SourceMessageID: "cal-1",
			MessageType:     "calendar_event",
			SentAt:          sql.NullTime{Time: evtStart, Valid: true},
			Subject:         sql.NullString{String: "Budget Sync", Valid: true},
		},
		Conversation: &store.ConversationPersistData{
			SourceConversationID: "cal-1",
			ConversationType:     "calendar",
			Title:                "Budget Sync",
		},
		RawMIME:   []byte(rawEvt),
		RawFormat: "gcal_json",
		Metadata:  &sql.NullString{String: `{"calendar_id":"owner@example.test"}`, Valid: true},
	})
	require.NoError(err)
	require.NoError(f.Store.ReplaceMessageRecipients(evtID, "to", []int64{alice}, []string{"Alice"}))

	src := projectedSources(t, f, day.Add(time.Hour))
	return f, src, alicePerson.ID, msg1, msg2, "evt:" + strconv.FormatInt(evtID, 10)
}

func TestTimelinePartialPersonHandle(t *testing.T) {
	f := storetest.New(t)
	id := f.EnsureParticipant("alice@example.test", "@alice", "example.test")
	src := timeline.Sources{Store: f.Store}
	result, err := timeline.Build(t.Context(), src, timeline.Request{With: "@ali", Scope: timeline.Scope{Owner: true}})
	require.NoError(t, err)
	require.NotNil(t, result.Person)
	assert.Equal(t, id, result.Person.ParticipantID)
}

func TestTimelinePartialPersonName(t *testing.T) {
	f := storetest.New(t)
	alice := f.EnsureParticipant("alice@example.test", "Alice", "example.test")
	alicePerson, _, err := f.Store.CreatePersonFromParticipant(alice)
	require.NoError(t, err)
	alicia := f.EnsureParticipant("alicia@example.test", "Alicia", "example.test")
	src := timeline.Sources{Store: f.Store}
	request := timeline.Request{With: "Ali", Scope: timeline.Scope{Owner: true}}
	_, err = timeline.Build(t.Context(), src, request)
	var ambiguous *timeline.ErrAmbiguousReference
	require.ErrorAs(t, err, &ambiguous)
	require.Len(t, ambiguous.Candidates, 2)
	assert.Equal(t, alicePerson.ID, ambiguous.Candidates[0].PersonID)
	assert.Equal(t, alicia, ambiguous.Candidates[1].ParticipantID)

	f.EnsureParticipant("alice.smith@example.test", "Alice Smith", "example.test")
	for _, ref := range []string{fmt.Sprintf("person:%d", alicePerson.ID), fmt.Sprintf("participant:%d", alicia), "Alice"} {
		request.With = ref
		result, err := timeline.Build(t.Context(), src, request)
		require.NoError(t, err, ref)
		require.NotNil(t, result.Person)
		if ref == fmt.Sprintf("participant:%d", alicia) {
			assert.Equal(t, alicia, result.Person.ParticipantID)
		} else {
			assert.Equal(t, alicePerson.ID, result.Person.PersonID)
		}
	}

	request.With = "ali%"
	_, err = timeline.Build(t.Context(), src, request)
	assert.ErrorIs(t, err, timeline.ErrUnknownReference)
}

func TestTimelinePartialUnicodePersonName(t *testing.T) {
	f := storetest.New(t)
	elodie := f.EnsureParticipant("elodie@example.test", "Élodie", "example.test")
	elodiePerson, _, err := f.Store.CreatePersonFromParticipant(elodie)
	require.NoError(t, err)
	elona := f.EnsureParticipant("elona@example.test", "Élona", "example.test")

	_, err = timeline.Build(t.Context(), timeline.Sources{Store: f.Store}, timeline.Request{With: "élo", Scope: timeline.Scope{Owner: true}})
	var ambiguous *timeline.ErrAmbiguousReference
	require.ErrorAs(t, err, &ambiguous)
	require.Len(t, ambiguous.Candidates, 2)
	assert.Equal(t, elodiePerson.ID, ambiguous.Candidates[0].PersonID)
	assert.Equal(t, elona, ambiguous.Candidates[1].ParticipantID)
}

func TestTimelineAnchorDailyNotes(t *testing.T) {
	f, src, _, msg1, msg2, _ := seedTimelineArchive(t)
	for _, date := range []string{"2026-10-20", "2026-10-21"} {
		_, err := f.Store.CreateDailyNoteEntryContext(t.Context(), store.DailyNoteEntryInput{
			LocalDate: date, Body: "Note for " + date, Author: "owner",
		})
		require.NoError(t, err)
	}

	tl, err := timeline.Build(t.Context(), src, timeline.Request{
		Around: "2026-10-21",
		Scope:  timeline.Scope{Owner: true},
	})
	require.NoError(t, err)
	var bodies []string
	var mailIDs []int64
	for _, entry := range tl.History {
		if entry.Burst != nil {
			mailIDs = append(mailIDs, entry.Burst.AnchorMessageID)
		}
		if entry.Note != nil {
			bodies = append(bodies, entry.Note.Body.Text)
		}
	}
	assert.NotEmpty(t, mailIDs)
	assert.Subset(t, []int64{msg1, msg2}, mailIDs)
	assert.Equal(t, []string{"Note for 2026-10-21", "Met Alice about Q4 targets"}, bodies)
}

func TestTimelineAnchorSkippedDate(t *testing.T) {
	f := storetest.New(t)
	loc, err := time.LoadLocation("Pacific/Apia")
	require.NoError(t, err)
	for _, date := range []string{"2011-12-30", "2011-12-31"} {
		_, err := f.Store.CreateDailyNoteEntryContext(t.Context(), store.DailyNoteEntryInput{
			LocalDate: date, Body: date, Author: "owner",
		})
		require.NoError(t, err)
	}
	tl, err := timeline.Build(t.Context(), timeline.Sources{Store: f.Store, Location: loc}, timeline.Request{
		Around: "2011-12-30", Scope: timeline.Scope{Owner: true},
	})
	require.NoError(t, err)
	require.Len(t, tl.History, 1)
	require.NotNil(t, tl.History[0].Note)
	assert.Equal(t, "2011-12-30", tl.History[0].Note.Body.Text)

	// Mail on the 31st brings in both notes, which share the same midnight.
	at := time.Date(2011, 12, 31, 14, 0, 0, 0, loc)
	f.NewMessage().WithSourceMessageID("apia-mail").WithSentAt(at).Create(t, f.Store)
	projector, err := activity.NewProjector(f.Store, activity.Options{Timezone: loc.String()})
	require.NoError(t, err)
	_, err = projector.RunOnce(t.Context())
	require.NoError(t, err)
	for range 100 {
		tl, err := timeline.Build(t.Context(), timeline.Sources{Store: f.Store, Location: loc}, timeline.Request{
			Around: "2011-12-30", Scope: timeline.Scope{Owner: true},
		})
		require.NoError(t, err)
		var bodies []string
		for _, entry := range tl.History {
			if entry.Note != nil {
				bodies = append(bodies, entry.Note.Body.Text)
			}
		}
		require.Equal(t, []string{"2011-12-30", "2011-12-31"}, bodies)
	}
}

func TestTimelineAnchorEqualTimeNoteOrder(t *testing.T) {
	f := storetest.New(t)
	const day = "2001-01-01"
	// Backdated notes share midnight. Include IDs on both sides of 10.
	for i := 1; i <= 10; i++ {
		_, err := f.Store.CreateDailyNoteEntryContext(t.Context(), store.DailyNoteEntryInput{
			LocalDate: day, Body: strconv.Itoa(i), Author: "owner",
		})
		require.NoError(t, err)
	}
	tl, err := timeline.Build(t.Context(), timeline.Sources{Store: f.Store}, timeline.Request{
		Around: day, Scope: timeline.Scope{Owner: true},
	})
	require.NoError(t, err)
	require.Len(t, tl.History, 10)
	for i, entry := range tl.History {
		require.NotNil(t, entry.Note)
		require.Equal(t, strconv.Itoa(i+1), entry.Note.Body.Text)
	}
}

func TestTimelineDayRelationshipAnchorAndCalendarPermission(t *testing.T) {
	f, src, alicePersonID, msg1, msg2, evtRef := seedTimelineArchive(t)

	t.Run("owner day view includes bursts, meetings, and upcoming", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		tl, err := timeline.Build(t.Context(), src, timeline.Request{
			Date:  "2026-10-22",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		assert.Equal(timeline.ModeDay, tl.Mode)
		require.Len(tl.Days, 1)
		require.Len(tl.Days[0].Bursts, 1)
		assert.Equal(msg2, tl.Days[0].Bursts[0].Burst.AnchorMessageID)
		assert.Equal("Looks great", tl.Days[0].Bursts[0].Burst.Snippet.Text)
		assert.Equal(1, tl.Days[0].Bursts[0].Burst.Inbound)
		assert.Equal(1, tl.Days[0].Bursts[0].Burst.Outbound)
		require.Len(tl.Days[0].Meetings, 1)
		assert.Equal("Budget Sync", tl.Days[0].Meetings[0].Meeting.Title.Text)
		require.Len(tl.Upcoming, 1)

		raw, err := json.Marshal(tl)
		require.NoError(err)
		assert.Contains(string(raw), "Budget Sync")

		md := timeline.Markdown(tl)
		assert.Contains(md, "2026-10-22 16:00-16:30 [meeting] Budget Sync") // Upcoming includes date
		assert.Contains(md, "- 16:00-16:30 [meeting] Budget Sync")          // Dated day section stays clock-only
		assert.Contains(md, "Looks great")
	})

	t.Run("delegated message.read without calendar.event.read omits meetings and forbids evt anchor", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		scopedCtx := sourcescope.WithSourceIDs(t.Context(), []int64{f.Source.ID})
		scope := timeline.Scope{
			Owner:         false,
			AllowCalendar: false,
			OpenTools:     []string{"get_message"},
		}
		tl, err := timeline.Build(scopedCtx, src, timeline.Request{
			Date:  "2026-10-22",
			Scope: scope,
		})
		require.NoError(err)
		require.Len(tl.Days, 1)
		assert.Empty(tl.Days[0].Meetings)
		assert.Empty(tl.Upcoming)
		assert.Contains(tl.OmittedSections, "meetings")
		assert.Contains(tl.OmittedSections, "upcoming")
		for _, open := range tl.Days[0].Bursts[0].Open {
			assert.Equal("get_message", open.Tool)
		}

		_, err = timeline.Build(scopedCtx, src, timeline.Request{
			Around: evtRef,
			Scope:  scope,
		})
		require.ErrorIs(err, timeline.ErrForbidden)
	})

	t.Run("relationship view includes current brief, person meetings, daily notes, and ambiguity", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		_, err := timeline.Build(t.Context(), src, timeline.Request{
			With:  "Alice",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		var ambig *timeline.ErrAmbiguousReference
		require.ErrorAs(err, &ambig)
		assert.Len(ambig.Candidates, 2)

		tl, err := timeline.Build(t.Context(), src, timeline.Request{
			With:  "alice@example.test",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		assert.Equal(timeline.ModeRelationship, tl.Mode)
		require.NotNil(tl.Person)
		assert.Equal(alicePersonID, tl.Person.PersonID)
		assert.Equal(int64(2), tl.Person.InteractionCount)
		require.NotNil(tl.Person.Brief, "version 0 must load current version-1 brief")
		assert.Equal("Current Alice brief", tl.Person.Brief.Text)

		var kinds []string
		for _, e := range tl.History {
			kinds = append(kinds, e.Kind)
		}
		assert.Contains(kinds, "burst")
		assert.Contains(kinds, "meeting")
		assert.Contains(kinds, "note")

		md := timeline.Markdown(tl)
		assert.Contains(md, "2026-10-22 16:00-16:30 [meeting] Budget Sync")
		assert.Contains(md, "2026-10-22 [note] Met Alice about Q4 targets")
	})

	t.Run("anchor view centers on exact message and before=0 after=0 skips surrounding meetings", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		msgRef := "msg:" + strconv.FormatInt(msg1, 10)
		tl, err := timeline.Build(t.Context(), src, timeline.Request{
			Around:    msgRef,
			Before:    0,
			BeforeSet: true,
			After:     0,
			AfterSet:  true,
			Scope:     timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		assert.Equal(timeline.ModeAnchor, tl.Mode)
		require.NotNil(tl.Anchor)
		assert.Equal(msgRef, tl.Anchor.Ref)
		require.Len(tl.History, 2, "before=0 after=0 must include only the daily note and anchor, without surrounding meetings")
		require.NotNil(tl.History[0].Note)
		assert.Equal("Met Alice about Q4 targets", tl.History[0].Note.Body.Text)
		assert.True(tl.History[1].Anchor)
		assert.Equal(msgRef, tl.History[1].Ref)
		require.NotNil(tl.History[1].Message)
		assert.Equal("Draft attached", tl.History[1].Message.Snippet.Text)
		_, err = json.Marshal(tl)
		require.NoError(err)
	})

	t.Run("invalid UTF-8 snippets are sanitized to valid UTF-8 on SQLite", func(t *testing.T) {
		if f.Store.IsPostgreSQL() {
			t.Skip("PostgreSQL rejects non-UTF-8 text on insert")
		}
		require, assert := require.New(t), assert.New(t)
		convInvalid, err := f.Store.EnsureConversation(t.Context(), f.Source.ID, "conv-bad-utf8", "Bad UTF8")
		require.NoError(err)
		at := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
		m := f.NewMessage().WithSourceMessageID("bad-utf8-1").WithSubject("Bad UTF8").WithSentAt(at).Build()
		m.ConversationID = convInvalid
		m.Snippet = sql.NullString{String: "Draft \xff invalid", Valid: true}
		badID, err := f.Store.UpsertMessage(m)
		require.NoError(err)
		projector, err := activity.NewProjector(f.Store, activity.Options{Timezone: "UTC"})
		require.NoError(err)
		_, err = projector.RunOnce(t.Context())
		require.NoError(err)

		dayTL, err := timeline.Build(t.Context(), src, timeline.Request{
			Date:  "2026-10-21",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		require.Len(dayTL.Days, 1)
		require.Len(dayTL.Days[0].Bursts, 1)
		assert.Equal("Draft \uFFFD invalid", dayTL.Days[0].Bursts[0].Burst.Snippet.Text)
		_, err = json.Marshal(dayTL)
		require.NoError(err)

		anchorTL, err := timeline.Build(t.Context(), src, timeline.Request{
			Around:    "msg:" + strconv.FormatInt(badID, 10),
			Before:    0,
			BeforeSet: true,
			After:     0,
			AfterSet:  true,
			Scope:     timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		require.Len(anchorTL.History, 1)
		assert.Equal("Draft \uFFFD invalid", anchorTL.History[0].Message.Snippet.Text)
	})

	t.Run("markdown preserves all-day start date across negative UTC offsets", func(t *testing.T) {
		assert := assert.New(t)
		ny, err := time.LoadLocation("America/New_York")
		require.NoError(t, err)
		tl := &timeline.Timeline{
			Mode:     timeline.ModeDay,
			Timezone: ny.String(),
			Window:   timeline.Window{From: "2026-10-21", To: "2026-10-22"},
			Upcoming: []timeline.Entry{
				{
					Kind:      "meeting",
					Ref:       "evt:42",
					AnchorRef: "evt:42",
					Time:      time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC),
					Meeting: &timeline.MeetingEntry{
						Title:     timeline.UntrustedText{Text: "Offsite"},
						Start:     time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC),
						AllDay:    true,
						StartDate: "2026-10-22",
					},
				},
			},
		}
		md := timeline.Markdown(tl)
		assert.Contains(md, "2026-10-22 all-day [meeting] Offsite")
		assert.NotContains(md, "2026-10-21 all-day")
	})

	t.Run("standalone transcripts appear in day and anchor views", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		trSrc, err := f.Store.GetOrCreateSource("granola", "owner@example.test")
		require.NoError(err)
		trAt := time.Date(2026, 10, 22, 15, 0, 0, 0, time.UTC)
		trID, err := f.Store.PersistMessage(&store.MessagePersistData{
			Message: &store.Message{
				SourceID:        trSrc.ID,
				SourceMessageID: "granola-standalone-1",
				MessageType:     "meeting_transcript",
				SentAt:          sql.NullTime{Time: trAt, Valid: true},
				Subject:         sql.NullString{String: "Ad-hoc Design Review", Valid: true},
			},
			Conversation: &store.ConversationPersistData{
				SourceConversationID: "granola-standalone-1",
				ConversationType:     "meeting",
				Title:                "Ad-hoc Design Review",
			},
			RawMIME:   []byte(`{"summary_text":"Discussed API"}`),
			RawFormat: "granola_json",
		})
		require.NoError(err)
		projector, err := activity.NewProjector(f.Store, activity.Options{Timezone: "UTC"})
		require.NoError(err)
		_, err = projector.RunOnce(t.Context())
		require.NoError(err)

		dayTL, err := timeline.Build(t.Context(), src, timeline.Request{
			Date:  "2026-10-22",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		require.Len(dayTL.Days, 1)
		wantRef := "msg:" + strconv.FormatInt(trID, 10)
		foundDay := false
		for _, m := range dayTL.Days[0].Meetings {
			if m.Ref == wantRef {
				foundDay = true
				assert.Equal("Ad-hoc Design Review", m.Meeting.Title.Text)
			}
		}
		assert.True(foundDay, "standalone transcript must appear in day meetings")

		anchorTL, err := timeline.Build(t.Context(), src, timeline.Request{
			Around:    "msg:" + strconv.FormatInt(msg1, 10),
			Before:    5,
			BeforeSet: true,
			After:     5,
			AfterSet:  true,
			Scope:     timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		foundAnchor := false
		for _, e := range anchorTL.History {
			if e.Kind == "meeting" && e.Ref == wantRef {
				foundAnchor = true
			}
		}
		assert.True(foundAnchor, "standalone transcript must appear in anchor view")

		// Delegated message.read on the transcript source WITHOUT calendar.event.read
		// must still return the standalone transcript (without calendar events or get_meeting_record).
		trScopedCtx := sourcescope.WithSourceIDs(t.Context(), []int64{trSrc.ID})
		trScope := timeline.Scope{Owner: false, AllowCalendar: false, OpenTools: []string{"get_message"}}
		delDayTL, err := timeline.Build(trScopedCtx, src, timeline.Request{
			Date:  "2026-10-22",
			Scope: trScope,
		})
		require.NoError(err)
		require.Len(delDayTL.Days, 1)
		require.Len(delDayTL.Days[0].Meetings, 1)
		assert.Equal(wantRef, delDayTL.Days[0].Meetings[0].Ref)
		for _, open := range delDayTL.Days[0].Meetings[0].Open {
			assert.Equal("get_message", open.Tool)
		}

		delAnchorTL, err := timeline.Build(trScopedCtx, src, timeline.Request{
			Around: "2026-10-22T15:00:00Z",
			Before: 5, BeforeSet: true,
			After: 5, AfterSet: true,
			Scope: trScope,
		})
		require.NoError(err)
		assert.Contains(delAnchorTL.OmittedSections, "notes")
		foundDelAnchor := false
		for _, e := range delAnchorTL.History {
			assert.Nil(e.Note)
			if e.Kind == "meeting" && e.Ref == wantRef {
				foundDelAnchor = true
			}
		}
		assert.True(foundDelAnchor, "delegated message.read anchor must include standalone transcript from granted source")

		// Linking a transcript to evtRef and anchoring on evtRef must not duplicate that transcript.
		linkedTrID, err := f.Store.PersistMessage(&store.MessagePersistData{
			Message: &store.Message{
				SourceID:        trSrc.ID,
				SourceMessageID: "granola-linked-budget",
				MessageType:     "meeting_transcript",
				SentAt:          sql.NullTime{Time: time.Date(2026, 10, 22, 16, 0, 0, 0, time.UTC), Valid: true},
				Subject:         sql.NullString{String: "Budget Sync Notes", Valid: true},
			},
			Conversation: &store.ConversationPersistData{
				SourceConversationID: "granola-linked-budget",
				ConversationType:     "meeting",
				Title:                "Budget Sync Notes",
			},
			RawMIME:   []byte(`{"summary_text":"Budget notes"}`),
			RawFormat: "granola_json",
		})
		require.NoError(err)
		parsedEv, err := store.ParseMeetingLinkRef(evtRef)
		require.NoError(err)
		parsedTr, err := store.ParseMeetingLinkRef("msg:" + strconv.FormatInt(linkedTrID, 10))
		require.NoError(err)
		_, err = f.Store.DecideMeetingLinkContext(t.Context(), parsedEv, parsedTr, "link")
		require.NoError(err)
		_, err = projector.RunOnce(t.Context())
		require.NoError(err)

		evtAnchorTL, err := timeline.Build(t.Context(), src, timeline.Request{
			Around: evtRef,
			Before: 5, BeforeSet: true,
			After: 5, AfterSet: true,
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		linkedTrRef := "msg:" + strconv.FormatInt(linkedTrID, 10)
		for _, e := range evtAnchorTL.History {
			assert.NotEqual(linkedTrRef, e.Ref, "anchor calendar event's linked transcript must not appear twice")
		}
	})

	t.Run("backdated notes order by local_date and windowed person notes avoid pre-filter truncation", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		// Add a backdated note for 2026-10-01 (created today).
		_, err := f.Store.CreateDailyNoteEntryContext(t.Context(), store.DailyNoteEntryInput{
			LocalDate: "2026-10-01",
			Body:      "Backdated kickoff note",
			Author:    "owner",
			PersonIDs: []int64{alicePersonID},
		})
		require.NoError(err)
		// Add 26 newer notes on 2026-10-21 so they sort ahead of 2026-10-01 in
		// newest-first order and exceed maxNotesPerDay.
		for i := range 26 {
			_, err := f.Store.CreateDailyNoteEntryContext(t.Context(), store.DailyNoteEntryInput{
				LocalDate: "2026-10-21",
				Body:      fmt.Sprintf("Newer note %d", i),
				Author:    "owner",
				PersonIDs: []int64{alicePersonID},
			})
			require.NoError(err)
		}

		// Windowed query for 2026-10-01..2026-10-02 must find the backdated note
		// without being dropped behind the 26 newer notes, and its Entry.Time
		// must reflect 2026-10-01 (not CreatedAt).
		winTL, err := timeline.Build(t.Context(), src, timeline.Request{
			With:  "alice@example.test",
			From:  "2026-10-01",
			To:    "2026-10-02",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		var backdated *timeline.Entry
		for i := range winTL.History {
			if winTL.History[i].Kind == "note" && winTL.History[i].AnchorRef == "2026-10-01" {
				backdated = &winTL.History[i]
			}
		}
		require.NotNil(backdated, "windowed relationship view must return matching note despite 26 newer notes")
		assert.Equal("2026-10-01", backdated.Time.UTC().Format(time.DateOnly))

		// Relationship view with only --to (valid or malformed) must reject.
		_, err = timeline.Build(t.Context(), src, timeline.Request{
			With:  "alice@example.test",
			To:    "2026-10-22",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.ErrorIs(err, timeline.ErrInvalidRequest)
		_, err = timeline.Build(t.Context(), src, timeline.Request{
			With:  "alice@example.test",
			To:    "not-a-date",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.ErrorIs(err, timeline.ErrInvalidRequest)

		// Unbounded query must return newest notes first and report Truncated.
		allTL, err := timeline.Build(t.Context(), src, timeline.Request{
			With:  "alice@example.test",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		assert.True(allTL.Truncated)
		assert.Equal("2026-10-22", allTL.Window.To, "backdated note CreatedAt must not extend Window.To past 2026-10-22")
	})

	t.Run("multi-day all-day and timed meetings appear on overlapped days and render end date in Markdown", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		calSrc, err := f.Store.GetOrCreateSource("gcal", "owner@example.test")
		require.NoError(err)
		// All-day Monday 2026-10-19 .. Friday 2026-10-23 (exclusive end 2026-10-24) with Alice.
		rawAllDay := `{"id":"evt-week-offsite","status":"confirmed","start":{"date":"2026-10-19"},"end":{"date":"2026-10-24"},"attendees":[{"email":"alice@example.test","displayName":"Alice"}]}`
		offsiteID, err := f.Store.PersistMessage(&store.MessagePersistData{
			Message: &store.Message{
				SourceID:        calSrc.ID,
				SourceMessageID: "cal-week-offsite",
				MessageType:     "calendar_event",
				SentAt:          sql.NullTime{Time: time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC), Valid: true},
				Subject:         sql.NullString{String: "Team Offsite", Valid: true},
			},
			Conversation: &store.ConversationPersistData{
				SourceConversationID: "cal-week-offsite",
				ConversationType:     "calendar",
				Title:                "Team Offsite",
			},
			RawMIME:   []byte(rawAllDay),
			RawFormat: "gcal_json",
			Metadata:  &sql.NullString{String: `{"calendar_id":"owner@example.test"}`, Valid: true},
		})
		require.NoError(err)
		alicePart := f.EnsureParticipant("alice@example.test", "Alice", "example.test")
		require.NoError(f.Store.ReplaceMessageRecipients(offsiteID, "to", []int64{alicePart}, []string{"Alice"}))

		// Overnight timed meeting 2026-10-20 23:00 .. 2026-10-21 01:00 UTC with Alice.
		rawOvernight := `{"id":"evt-overnight","status":"confirmed","start":{"dateTime":"2026-10-20T23:00:00Z"},"end":{"dateTime":"2026-10-21T01:00:00Z"},"attendees":[{"email":"alice@example.test","displayName":"Alice"}]}`
		overnightID, err := f.Store.PersistMessage(&store.MessagePersistData{
			Message: &store.Message{
				SourceID:        calSrc.ID,
				SourceMessageID: "cal-overnight",
				MessageType:     "calendar_event",
				SentAt:          sql.NullTime{Time: time.Date(2026, 10, 20, 23, 0, 0, 0, time.UTC), Valid: true},
				Subject:         sql.NullString{String: "Release Cutover", Valid: true},
			},
			Conversation: &store.ConversationPersistData{
				SourceConversationID: "cal-overnight",
				ConversationType:     "calendar",
				Title:                "Release Cutover",
			},
			RawMIME:   []byte(rawOvernight),
			RawFormat: "gcal_json",
			Metadata:  &sql.NullString{String: `{"calendar_id":"owner@example.test"}`, Valid: true},
		})
		require.NoError(err)
		require.NoError(f.Store.ReplaceMessageRecipients(overnightID, "to", []int64{alicePart}, []string{"Alice"}))

		projector, err := activity.NewProjector(f.Store, activity.Options{Timezone: "UTC"})
		require.NoError(err)
		_, err = projector.RunOnce(t.Context())
		require.NoError(err)

		wedTL, err := timeline.Build(t.Context(), src, timeline.Request{
			Date:  "2026-10-21",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		require.Len(wedTL.Days, 1)
		foundOffsite, foundOvernight := false, false
		for _, m := range wedTL.Days[0].Meetings {
			if m.Meeting == nil {
				continue
			}
			if m.Meeting.Title.Text == "Team Offsite" {
				foundOffsite = true
				assert.True(m.Meeting.AllDay)
				assert.Equal("2026-10-19", m.Meeting.StartDate)
			}
			if m.Meeting.Title.Text == "Release Cutover" {
				foundOvernight = true
			}
		}
		assert.True(foundOffsite, "Wednesday day view must include overlapping Mon-Fri all-day meeting")
		assert.True(foundOvernight, "Wednesday day view must include overlapping overnight timed meeting")
		// Overnight timed meeting in dated day section must show BOTH start and end dates,
		// and multi-day all-day meeting must show its occupied inclusive date range.
		wedMD := timeline.Markdown(wedTL)
		assert.Contains(wedMD, "- 2026-10-20 23:00-2026-10-21 01:00 [meeting] Release Cutover")
		assert.Contains(wedMD, "- 2026-10-19..2026-10-23 all-day [meeting] Team Offsite")

		// Relationship view on Wednesday must also include both overlapping meetings.
		relWedTL, err := timeline.Build(t.Context(), src, timeline.Request{
			With:  "alice@example.test",
			Date:  "2026-10-21",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		relFoundOffsite, relFoundOvernight := false, false
		for _, e := range relWedTL.History {
			if e.Meeting == nil {
				continue
			}
			if e.Meeting.Title.Text == "Team Offsite" {
				relFoundOffsite = true
			}
			if e.Meeting.Title.Text == "Release Cutover" {
				relFoundOvernight = true
			}
		}
		assert.True(relFoundOffsite, "relationship view on Wednesday must include overlapping all-day meeting")
		assert.True(relFoundOvernight, "relationship view on Wednesday must include overlapping overnight timed meeting")

		// Multi-day timed event in Markdown Upcoming must show both start and end dates.
		multiMD := timeline.Markdown(&timeline.Timeline{
			Mode:     timeline.ModeDay,
			Timezone: "UTC",
			Window:   timeline.Window{From: "2026-10-22", To: "2026-10-22"},
			Upcoming: []timeline.Entry{
				{
					Kind:      "meeting",
					Ref:       "evt:77",
					AnchorRef: "evt:77",
					Time:      time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC),
					Meeting: &timeline.MeetingEntry{
						Title: timeline.UntrustedText{Text: "Annual Summit"},
						Start: time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC),
						End:   time.Date(2026, 10, 24, 17, 0, 0, 0, time.UTC),
					},
				},
			},
		})
		assert.Contains(multiMD, "2026-10-22 09:00-2026-10-24 17:00 [meeting] Annual Summit")
	})

	t.Run("configured timezone mismatch with activity index requires rebuild", func(t *testing.T) {
		ny, err := time.LoadLocation("America/New_York")
		require.NoError(t, err)
		mismatched := src
		mismatched.Location = ny
		_, err = timeline.Build(t.Context(), mismatched, timeline.Request{
			Date:  "2026-10-22",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.ErrorIs(t, err, timeline.ErrActivityRebuildRequired)
	})

	t.Run("markdown renders loop responsibility and incomplete coverage warning", func(t *testing.T) {
		assert := assert.New(t)
		ts := time.Date(2026, 10, 22, 10, 0, 0, 0, time.UTC)
		tl := &timeline.Timeline{
			Mode:                    timeline.ModeDay,
			Timezone:                "UTC",
			Window:                  timeline.Window{From: "2026-10-22", To: "2026-10-22"},
			LoopsIncomplete:         true,
			LoopsSkippedUnparseable: 2,
			CalendarWarnings: []timeline.CalendarWarning{
				{Ref: "evt:99", Reason: "unsupported recurrence"},
			},
			Days: []timeline.Day{{Date: "2026-10-22"}},
			OpenLoops: []timeline.Entry{
				{
					Kind:      "loop",
					AnchorRef: "msg:1",
					Time:      ts,
					Loop: &timeline.LoopEntry{
						Kind:      loops.ReplyOwed,
						Channel:   "email",
						Person:    timeline.Person{Name: "Alice"},
						OwedSince: ts,
						Summary:   timeline.UntrustedText{Text: "Need signoff"},
					},
				},
				{
					Kind:      "loop",
					AnchorRef: "msg:2",
					Time:      ts,
					Loop: &timeline.LoopEntry{
						Kind:      loops.AwaitingReply,
						Channel:   "chat",
						Person:    timeline.Person{Name: "Bob"},
						OwedSince: ts,
						Summary:   timeline.UntrustedText{Text: "Sent proposal"},
					},
				},
			},
		}
		md := timeline.Markdown(tl)
		assert.Contains(md, "[waiting on you · email]")
		assert.Contains(md, "[waiting on them · chat]")
		assert.Contains(md, "Open loops coverage is incomplete")
		assert.Contains(md, "2 stored messages could not be read, so a reply in one may have settled a loop.")
		assert.Contains(md, "## Calendar warnings")
		assert.Contains(md, "- evt:99: unsupported recurrence")
		assert.Contains(md, "some calendar series could not be expanded")
	})

	t.Run("anchor equal-timestamp messages are included for datetime and sibling message anchors", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		ts := time.Date(2026, 10, 19, 10, 0, 0, 0, time.UTC)
		convA, err := f.Store.EnsureConversation(t.Context(), f.Source.ID, "eq-conv-a", "Eq A")
		require.NoError(err)
		convB, err := f.Store.EnsureConversation(t.Context(), f.Source.ID, "eq-conv-b", "Eq B")
		require.NoError(err)
		mA := f.NewMessage().WithSourceMessageID("eq-a").WithSubject("Eq A").WithSentAt(ts).Build()
		mA.ConversationID = convA
		mA.Snippet = sql.NullString{String: "Same timestamp A", Valid: true}
		idA, err := f.Store.UpsertMessage(mA)
		require.NoError(err)
		mB := f.NewMessage().WithSourceMessageID("eq-b").WithSubject("Eq B").WithSentAt(ts).Build()
		mB.ConversationID = convB
		mB.Snippet = sql.NullString{String: "Same timestamp B", Valid: true}
		idB, err := f.Store.UpsertMessage(mB)
		require.NoError(err)
		projector, err := activity.NewProjector(f.Store, activity.Options{Timezone: "UTC"})
		require.NoError(err)
		_, err = projector.RunOnce(t.Context())
		require.NoError(err)

		// Datetime anchor matching exact timestamp must include both messages.
		dtTL, err := timeline.Build(t.Context(), src, timeline.Request{
			Around: ts.Format(time.RFC3339),
			Scope:  timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		foundA, foundB := false, false
		for _, e := range dtTL.History {
			if e.Burst != nil && e.Burst.AnchorMessageID == idA {
				foundA = true
			}
			if e.Burst != nil && e.Burst.AnchorMessageID == idB {
				foundB = true
			}
		}
		assert.True(foundA && foundB, "datetime anchor must include messages at the exact anchor timestamp")

		// Message anchor at idA must include sibling message idB at the same timestamp.
		msgTL, err := timeline.Build(t.Context(), src, timeline.Request{
			Around: "msg:" + strconv.FormatInt(idA, 10),
			Scope:  timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		foundSibling := false
		for _, e := range msgTL.History {
			if e.Burst != nil && e.Burst.AnchorMessageID == idB {
				foundSibling = true
			}
		}
		assert.True(foundSibling, "message anchor must include sibling messages sharing its exact timestamp")
	})

	t.Run("multi-day view keeps earlier day bursts when today exceeds per-day cap", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		yday := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)
		today := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
		convY, err := f.Store.EnsureConversation(t.Context(), f.Source.ID, "yday-conv", "Yesterday")
		require.NoError(err)
		mY := f.NewMessage().WithSourceMessageID("yday-msg").WithSubject("Yesterday").WithSentAt(yday).Build()
		mY.ConversationID = convY
		mY.Snippet = sql.NullString{String: "Yesterday burst", Valid: true}
		_, err = f.Store.UpsertMessage(mY)
		require.NoError(err)
		for i := range 65 {
			cID, err := f.Store.EnsureConversation(t.Context(), f.Source.ID, fmt.Sprintf("busy-conv-%d", i), fmt.Sprintf("Busy %d", i))
			require.NoError(err)
			m := f.NewMessage().WithSourceMessageID(fmt.Sprintf("busy-msg-%d", i)).WithSubject(fmt.Sprintf("Busy %d", i)).WithSentAt(today.Add(time.Duration(i) * time.Minute)).Build()
			m.ConversationID = cID
			m.Snippet = sql.NullString{String: fmt.Sprintf("Busy snippet %d", i), Valid: true}
			_, err = f.Store.UpsertMessage(m)
			require.NoError(err)
		}
		projector, err := activity.NewProjector(f.Store, activity.Options{Timezone: "UTC"})
		require.NoError(err)
		_, err = projector.RunOnce(t.Context())
		require.NoError(err)

		tl, err := timeline.Build(t.Context(), src, timeline.Request{
			From:  "2026-10-17",
			To:    "2026-10-18",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		assert.True(tl.Truncated)
		require.Len(tl.Days, 2)
		assert.Equal("2026-10-18", tl.Days[0].Date)
		assert.Len(tl.Days[0].Bursts, 30)
		assert.Equal("2026-10-17", tl.Days[1].Date)
		require.Len(tl.Days[1].Bursts, 1)
		assert.Equal("Yesterday burst", tl.Days[1].Bursts[0].Burst.Snippet.Text)
	})

	t.Run("anchor caps surrounding meetings before resolving links and sets Truncated", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		calSrc, err := f.Store.GetOrCreateSource("gcal", "owner@example.test")
		require.NoError(err)
		base := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
		for i := range 22 {
			st := base.Add(time.Duration(i) * 15 * time.Minute)
			en := st.Add(10 * time.Minute)
			key := fmt.Sprintf("cap-cal-%d", i)
			raw := fmt.Sprintf(`{"id":%q,"status":"confirmed","start":{"dateTime":%q},"end":{"dateTime":%q}}`, key, st.Format(time.RFC3339), en.Format(time.RFC3339))
			_, err := f.Store.PersistMessage(&store.MessagePersistData{
				Message:      &store.Message{SourceID: calSrc.ID, SourceMessageID: key, MessageType: "calendar_event", Subject: sql.NullString{String: key, Valid: true}},
				Conversation: &store.ConversationPersistData{SourceConversationID: key, ConversationType: "calendar", Title: key},
				RawMIME:      []byte(raw), RawFormat: "gcal_json",
				Metadata: &sql.NullString{String: `{"calendar_id":"owner@example.test"}`, Valid: true},
			})
			require.NoError(err)
		}
		tl, err := timeline.Build(t.Context(), src, timeline.Request{
			Around:    "msg:" + strconv.FormatInt(msg1, 10),
			Before:    5,
			BeforeSet: true,
			After:     5,
			AfterSet:  true,
			Scope:     timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		assert.True(tl.Truncated)
		meetingCount := 0
		for _, e := range tl.History {
			if e.Kind == "meeting" {
				meetingCount++
			}
		}
		assert.Equal(20, meetingCount)
	})

	t.Run("relationship view for meetings-only unbound participant returns meetings and transcripts", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		calSrc, err := f.Store.GetOrCreateSource("gcal", "owner@example.test")
		require.NoError(err)
		trSrc, err := f.Store.GetOrCreateSource("granola", "owner@example.test")
		require.NoError(err)
		grace := f.EnsureParticipant("grace@example.test", "Grace", "example.test")

		evStart := time.Date(2026, 10, 21, 14, 0, 0, 0, time.UTC)
		evRaw := fmt.Sprintf(`{"id":"evt-grace","status":"confirmed","start":{"dateTime":%q,"timeZone":"UTC"},"end":{"dateTime":%q,"timeZone":"UTC"},"attendees":[{"email":"grace@example.test","displayName":"Grace"}]}`,
			evStart.Format(time.RFC3339), evStart.Add(30*time.Minute).Format(time.RFC3339))
		evID, err := f.Store.PersistMessage(&store.MessagePersistData{
			Message: &store.Message{
				SourceID:        calSrc.ID,
				SourceMessageID: "evt-grace",
				MessageType:     "calendar_event",
				SentAt:          sql.NullTime{Time: evStart, Valid: true},
				Subject:         sql.NullString{String: "Grace Sync", Valid: true},
			},
			Conversation: &store.ConversationPersistData{
				SourceConversationID: "evt-grace",
				ConversationType:     "calendar",
				Title:                "Grace Sync",
			},
			RawMIME:   []byte(evRaw),
			RawFormat: "gcal_json",
			Metadata:  &sql.NullString{String: `{"calendar_id":"owner@example.test"}`, Valid: true},
		})
		require.NoError(err)
		require.NoError(f.Store.ReplaceMessageRecipients(evID, "to", []int64{grace}, []string{"Grace"}))

		trStart := time.Date(2026, 10, 22, 11, 0, 0, 0, time.UTC)
		trID, err := f.Store.PersistMessage(&store.MessagePersistData{
			Message: &store.Message{
				SourceID:        trSrc.ID,
				SourceMessageID: "tr-grace",
				MessageType:     "meeting_transcript",
				SentAt:          sql.NullTime{Time: trStart, Valid: true},
				Subject:         sql.NullString{String: "Grace Debrief", Valid: true},
			},
			Conversation: &store.ConversationPersistData{
				SourceConversationID: "tr-grace",
				ConversationType:     "meeting",
				Title:                "Grace Debrief",
			},
			RawMIME:   []byte(`{"summary_text":"Debrief notes"}`),
			RawFormat: "granola_json",
		})
		require.NoError(err)
		require.NoError(f.Store.ReplaceMessageRecipients(trID, "to", []int64{grace}, []string{"Grace"}))

		projector, err := activity.NewProjector(f.Store, activity.Options{Timezone: "UTC"})
		require.NoError(err)
		_, err = projector.RunOnce(t.Context())
		require.NoError(err)

		tl, err := timeline.Build(t.Context(), src, timeline.Request{
			With:  "grace@example.test",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		require.NotNil(tl.Person)
		assert.Equal(int64(0), tl.Person.PersonID)
		assert.Equal(grace, tl.Person.ParticipantID)
		assert.Nil(tl.Person.Brief)
		assert.Empty(tl.OpenLoops)
		require.Len(tl.History, 2)
		assert.Equal("meeting", tl.History[0].Kind)
		assert.Equal("Grace Debrief", tl.History[0].Meeting.Title.Text)
		assert.Equal("meeting", tl.History[1].Kind)
		assert.Equal("Grace Sync", tl.History[1].Meeting.Title.Text)
		assert.Equal("2026-10-21", tl.Window.From)
		assert.Equal("2026-10-22", tl.Window.To)
	})

	t.Run("anchor mode rejects incompatible date options", func(t *testing.T) {
		require := require.New(t)
		for _, req := range []timeline.Request{
			{Around: "msg:" + strconv.FormatInt(msg1, 10), Date: "2026-10-01", Scope: timeline.Scope{Owner: true, AllowCalendar: true}},
			{Around: "msg:" + strconv.FormatInt(msg1, 10), Date: "not-a-date", Scope: timeline.Scope{Owner: true, AllowCalendar: true}},
			{Around: "msg:" + strconv.FormatInt(msg1, 10), From: "2026-10-01", To: "2026-10-02", Scope: timeline.Scope{Owner: true, AllowCalendar: true}},
			{Around: "msg:" + strconv.FormatInt(msg1, 10), Days: 3, Scope: timeline.Scope{Owner: true, AllowCalendar: true}},
		} {
			_, err := timeline.Build(t.Context(), src, req)
			require.ErrorIs(err, timeline.ErrInvalidRequest)
		}
	})

	t.Run("anchor mode explains the accepted formats for unsupported input", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		for _, around := range []string{"Dec 15", "Dec 15, 10:30", "   ", "msg:abc", "conv:0", "evt:bad"} {
			_, err := timeline.Build(t.Context(), src, timeline.Request{Around: around, Scope: timeline.Scope{Owner: true, AllowCalendar: true}})
			require.ErrorIs(err, timeline.ErrInvalidRequest, around)
			for _, format := range []string{"YYYY-MM-DD", "RFC3339", "msg:", "conv:", "evt:"} {
				assert.Contains(err.Error(), format, around)
			}
			assert.NotContains(err.Error(), "--around", around)
		}
	})

	t.Run("uninitialized activity index surfaces build guidance in Markdown even with notes", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		fresh := storetest.New(t)
		msg := fresh.NewMessage().WithSourceMessageID("unproj-1").WithSubject("Unprojected").WithSentAt(time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)).Build()
		_, err := fresh.Store.UpsertMessage(msg)
		require.NoError(err)
		_, err = fresh.Store.CreateDailyNoteEntryContext(t.Context(), store.DailyNoteEntryInput{
			LocalDate: "2026-10-22",
			Author:    "owner",
			Body:      "Manual note before activity build",
		})
		require.NoError(err)

		freshSrc := timeline.Sources{
			Store:    fresh.Store,
			Location: time.UTC,
			Clock:    func() time.Time { return time.Date(2026, 10, 22, 18, 0, 0, 0, time.UTC) },
		}
		tl, err := timeline.Build(t.Context(), freshSrc, timeline.Request{
			Date:  "2026-10-22",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		assert.True(tl.ActivityUninitialized)
		require.Len(tl.Days, 1)
		require.Len(tl.Days[0].Notes, 1)
		md := timeline.Markdown(tl)
		assert.Contains(md, "Manual note before activity build")
		assert.Contains(md, "Conversations will appear when activity has been indexed.")
		tl.Days[0].Notes = nil
		tl.ActivityUninitialized = false
		md = timeline.Markdown(tl)
		assert.Contains(md, "- (no projected activity)")
		assert.NotContains(md, "Conversations will appear when activity has been indexed.")
	})

	t.Run("over ten upcoming meetings tomorrow caps at ten and sets Truncated", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		fresh := storetest.New(t)
		calSrc, err := fresh.Store.GetOrCreateSource("gcal", "owner@example.test")
		require.NoError(err)
		tomorrow := time.Date(2026, 10, 23, 8, 0, 0, 0, time.UTC)
		for i := range 12 {
			st := tomorrow.Add(time.Duration(i) * 30 * time.Minute)
			en := st.Add(20 * time.Minute)
			key := fmt.Sprintf("up-tomorrow-%d", i)
			raw := fmt.Sprintf(`{"id":%q,"status":"confirmed","start":{"dateTime":%q},"end":{"dateTime":%q}}`, key, st.Format(time.RFC3339), en.Format(time.RFC3339))
			_, err := fresh.Store.PersistMessage(&store.MessagePersistData{
				Message:      &store.Message{SourceID: calSrc.ID, SourceMessageID: key, MessageType: "calendar_event", Subject: sql.NullString{String: key, Valid: true}},
				Conversation: &store.ConversationPersistData{SourceConversationID: key, ConversationType: "calendar", Title: key},
				RawMIME:      []byte(raw), RawFormat: "gcal_json",
				Metadata: &sql.NullString{String: `{"calendar_id":"owner@example.test"}`, Valid: true},
			})
			require.NoError(err)
		}
		proj, err := activity.NewProjector(fresh.Store, activity.Options{Timezone: "UTC"})
		require.NoError(err)
		_, err = proj.RunOnce(t.Context())
		require.NoError(err)

		freshSrc := timeline.Sources{
			Store:    fresh.Store,
			Location: time.UTC,
			Clock:    func() time.Time { return time.Date(2026, 10, 22, 18, 0, 0, 0, time.UTC) },
		}
		tl, err := timeline.Build(t.Context(), freshSrc, timeline.Request{
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		assert.Len(tl.Upcoming, 10)
		assert.True(tl.Truncated, "exceeding 10 upcoming meetings outside displayed dates must set Truncated")
	})

	t.Run("cancelled meeting anchor preserves status and renders cancelled label", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		calSrc, err := f.Store.GetOrCreateSource("gcal", "owner@example.test")
		require.NoError(err)
		cancelStart := time.Date(2026, 10, 22, 16, 0, 0, 0, time.UTC)
		rawCancel := fmt.Sprintf(`{"id":"evt-cancelled-anchor","status":"cancelled","start":{"dateTime":%q,"timeZone":"UTC"},"end":{"dateTime":%q,"timeZone":"UTC"}}`,
			cancelStart.Format(time.RFC3339), cancelStart.Add(30*time.Minute).Format(time.RFC3339))
		cancelID, err := f.Store.PersistMessage(&store.MessagePersistData{
			Message: &store.Message{
				SourceID:        calSrc.ID,
				SourceMessageID: "cal-cancelled-anchor",
				MessageType:     "calendar_event",
				SentAt:          sql.NullTime{Time: cancelStart, Valid: true},
				Subject:         sql.NullString{String: "Cancelled Sync", Valid: true},
			},
			Conversation: &store.ConversationPersistData{
				SourceConversationID: "cal-cancelled-anchor",
				ConversationType:     "calendar",
				Title:                "Cancelled Sync",
			},
			RawMIME:   []byte(rawCancel),
			RawFormat: "gcal_json",
			Metadata:  &sql.NullString{String: `{"calendar_id":"owner@example.test"}`, Valid: true},
		})
		require.NoError(err)

		tl, err := timeline.Build(t.Context(), src, timeline.Request{
			Around:    "evt:" + strconv.FormatInt(cancelID, 10),
			Before:    0,
			BeforeSet: true,
			After:     0,
			AfterSet:  true,
			Scope:     timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		require.Len(tl.History, 2)
		require.NotNil(tl.History[0].Note)
		require.NotNil(tl.History[1].Meeting)
		assert.Equal("cancelled", tl.History[1].Meeting.Status)
		md := timeline.Markdown(tl)
		assert.Contains(md, "[meeting cancelled] Cancelled Sync")
	})

	t.Run("uninitialized activity index returns setup guidance for message and conversation anchors", func(t *testing.T) {
		require := require.New(t)
		fresh := storetest.New(t)
		convID, err := fresh.Store.EnsureConversation(t.Context(), fresh.Source.ID, "unproj-conv", "Unprojected Thread")
		require.NoError(err)
		msg := fresh.NewMessage().WithSourceMessageID("unproj-anchor-1").WithSubject("Unprojected Thread").WithSentAt(time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)).Build()
		msg.ConversationID = convID
		msgID, err := fresh.Store.UpsertMessage(msg)
		require.NoError(err)

		freshSrc := timeline.Sources{
			Store:    fresh.Store,
			Location: time.UTC,
			Clock:    func() time.Time { return time.Date(2026, 10, 22, 18, 0, 0, 0, time.UTC) },
		}

		_, err = timeline.Build(t.Context(), freshSrc, timeline.Request{
			Around: "msg:" + strconv.FormatInt(msgID, 10),
			Scope:  timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.ErrorIs(err, timeline.ErrActivityRebuildRequired)

		_, err = timeline.Build(t.Context(), freshSrc, timeline.Request{
			Around: "conv:" + strconv.FormatInt(convID, 10),
			Scope:  timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.ErrorIs(err, timeline.ErrActivityRebuildRequired)

		// After initialization, genuinely missing references still return ErrUnknownReference.
		proj, err := activity.NewProjector(fresh.Store, activity.Options{Timezone: "UTC"})
		require.NoError(err)
		_, err = proj.RunOnce(t.Context())
		require.NoError(err)

		_, err = timeline.Build(t.Context(), freshSrc, timeline.Request{
			Around: "msg:999999",
			Scope:  timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.ErrorIs(err, timeline.ErrUnknownReference)

		_, err = timeline.Build(t.Context(), freshSrc, timeline.Request{
			Around: "conv:999999",
			Scope:  timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.ErrorIs(err, timeline.ErrUnknownReference)
	})

	t.Run("skipped-midnight DST date and crossing range preserve civil dates and calendar boundaries", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		spLoc, err := time.LoadLocation("America/Sao_Paulo")
		require.NoError(err)

		fresh := storetest.New(t)
		calSrc, err := fresh.Store.GetOrCreateSource("gcal", "owner@example.test")
		require.NoError(err)

		// America/Sao_Paulo skipped midnight 2018-11-04 00:00 (-03 -> -02 at 01:00).
		// 2018-11-04T02:30:00Z is 2018-11-03 23:30 -03 (Nov 3 local).
		// 2018-11-04T12:00:00Z is 2018-11-04 10:00 -02 (Nov 4 local).
		// 2018-11-05T12:00:00Z is 2018-11-05 10:00 -02 (Nov 5 local).
		for _, item := range []struct {
			key     string
			subject string
			sentAt  time.Time
		}{
			{"dst-nov3", "Nov 3 late message", time.Date(2018, 11, 4, 2, 30, 0, 0, time.UTC)},
			{"dst-nov4", "Nov 4 morning message", time.Date(2018, 11, 4, 12, 0, 0, 0, time.UTC)},
			{"dst-nov5", "Nov 5 morning message", time.Date(2018, 11, 5, 12, 0, 0, 0, time.UTC)},
		} {
			cID, err := fresh.Store.EnsureConversation(t.Context(), fresh.Source.ID, item.key, item.subject)
			require.NoError(err)
			m := fresh.NewMessage().WithSourceMessageID(item.key).WithSubject(item.subject).WithSentAt(item.sentAt).Build()
			m.ConversationID = cID
			m.Snippet = sql.NullString{String: item.subject, Valid: true}
			_, err = fresh.Store.UpsertMessage(m)
			require.NoError(err)
		}

		for _, note := range []struct {
			date string
			body string
		}{
			{"2018-11-03", "Nov 3 note"},
			{"2018-11-04", "Nov 4 note"},
			{"2018-11-05", "Nov 5 note"},
		} {
			_, err := fresh.Store.CreateDailyNoteEntryContext(t.Context(), store.DailyNoteEntryInput{
				LocalDate: note.date,
				Author:    "owner",
				Body:      note.body,
			})
			require.NoError(err)
		}

		for _, ev := range []struct {
			key   string
			title string
			start time.Time
			end   time.Time
		}{
			// Nov 3 23:15 -03 .. 23:45 -03 (must NOT appear on Nov 4).
			{"evt-dst-nov3", "Nov 3 Late Call", time.Date(2018, 11, 4, 2, 15, 0, 0, time.UTC), time.Date(2018, 11, 4, 2, 45, 0, 0, time.UTC)},
			// Nov 4 09:00 -02 .. 10:00 -02.
			{"evt-dst-nov4", "Nov 4 Morning Sync", time.Date(2018, 11, 4, 11, 0, 0, 0, time.UTC), time.Date(2018, 11, 4, 12, 0, 0, 0, time.UTC)},
		} {
			raw := fmt.Sprintf(`{"id":%q,"status":"confirmed","start":{"dateTime":%q},"end":{"dateTime":%q}}`,
				ev.key, ev.start.Format(time.RFC3339), ev.end.Format(time.RFC3339))
			_, err := fresh.Store.PersistMessage(&store.MessagePersistData{
				Message:      &store.Message{SourceID: calSrc.ID, SourceMessageID: ev.key, MessageType: "calendar_event", SentAt: sql.NullTime{Time: ev.start, Valid: true}, Subject: sql.NullString{String: ev.title, Valid: true}},
				Conversation: &store.ConversationPersistData{SourceConversationID: ev.key, ConversationType: "calendar", Title: ev.title},
				RawMIME:      []byte(raw), RawFormat: "gcal_json",
				Metadata: &sql.NullString{String: `{"calendar_id":"owner@example.test"}`, Valid: true},
			})
			require.NoError(err)
		}

		proj, err := activity.NewProjector(fresh.Store, activity.Options{Timezone: "America/Sao_Paulo"})
		require.NoError(err)
		_, err = proj.RunOnce(t.Context())
		require.NoError(err)

		spSrc := timeline.Sources{
			Store:    fresh.Store,
			Location: spLoc,
			Clock:    func() time.Time { return time.Date(2018, 11, 4, 15, 0, 0, 0, time.UTC) },
		}

		// 1. Single skipped-midnight date.
		dayTL, err := timeline.Build(t.Context(), spSrc, timeline.Request{
			Date:  "2018-11-04",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		assert.Equal(timeline.Window{From: "2018-11-04", To: "2018-11-04"}, dayTL.Window)
		require.Len(dayTL.Days, 1)
		assert.Equal("2018-11-04", dayTL.Days[0].Date)
		require.Len(dayTL.Days[0].Bursts, 1)
		assert.Equal("Nov 4 morning message", dayTL.Days[0].Bursts[0].Burst.Snippet.Text)
		require.Len(dayTL.Days[0].Notes, 1)
		assert.Equal("Nov 4 note", dayTL.Days[0].Notes[0].Note.Body.Text)
		assert.Equal("2018-11-04", dayTL.Days[0].Notes[0].Time.In(spLoc).Format(time.DateOnly))
		require.Len(dayTL.Days[0].Meetings, 1)
		assert.Equal("Nov 4 Morning Sync", dayTL.Days[0].Meetings[0].Meeting.Title.Text)

		// 2. Range crossing the skipped-midnight date.
		rangeTL, err := timeline.Build(t.Context(), spSrc, timeline.Request{
			From:  "2018-11-03",
			To:    "2018-11-05",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		assert.Equal(timeline.Window{From: "2018-11-03", To: "2018-11-05"}, rangeTL.Window)
		require.Len(rangeTL.Days, 3)
		assert.Equal("2018-11-05", rangeTL.Days[0].Date)
		assert.Equal("2018-11-04", rangeTL.Days[1].Date)
		assert.Equal("2018-11-03", rangeTL.Days[2].Date)
		require.Len(rangeTL.Days[0].Bursts, 1)
		assert.Equal("Nov 5 morning message", rangeTL.Days[0].Bursts[0].Burst.Snippet.Text)
		require.Len(rangeTL.Days[1].Bursts, 1)
		assert.Equal("Nov 4 morning message", rangeTL.Days[1].Bursts[0].Burst.Snippet.Text)
		require.Len(rangeTL.Days[2].Bursts, 1)
		assert.Equal("Nov 3 late message", rangeTL.Days[2].Bursts[0].Burst.Snippet.Text)
		require.Len(rangeTL.Days[1].Notes, 1)
		assert.Equal("Nov 4 note", rangeTL.Days[1].Notes[0].Note.Body.Text)

		// 3. Default --days window ending on the skipped-midnight date.
		defaultTL, err := timeline.Build(t.Context(), spSrc, timeline.Request{
			Days:  2,
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		assert.Equal(timeline.Window{From: "2018-11-03", To: "2018-11-04"}, defaultTL.Window)
		require.Len(defaultTL.Days, 2)
		assert.Equal("2018-11-04", defaultTL.Days[0].Date)
		assert.Equal("2018-11-03", defaultTL.Days[1].Date)
	})

	t.Run("all-day events across differing calendar and view timezones use civil dates for upcoming, anchoring, ordering, and windows", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		nyLoc, err := time.LoadLocation("America/New_York")
		require.NoError(err)

		fresh := storetest.New(t)
		alicePart := fresh.EnsureParticipant("alice-tz@example.test", "Alice TZ", "example.test")
		alicePerson, _, err := fresh.Store.CreatePersonFromParticipant(alicePart)
		require.NoError(err)
		_ = alicePerson

		calSrc, err := fresh.Store.GetOrCreateSource("gcal", "owner@example.test")
		require.NoError(err)
		require.NoError(fresh.Store.UpdateSourceSyncConfig(t.Context(), calSrc.ID, `{"calendar_id":"owner@example.test","time_zone":"UTC"}`))

		// Timed message with Alice on 2026-10-22 21:00 EDT (2026-10-23T01:00:00Z).
		msgAt := time.Date(2026, 10, 23, 1, 0, 0, 0, time.UTC)
		cID, err := fresh.Store.EnsureConversation(t.Context(), fresh.Source.ID, "tz-msg-conv", "Evening Check-in")
		require.NoError(err)
		m := fresh.NewMessage().WithSourceMessageID("tz-msg-1").WithSubject("Evening Check-in").WithSentAt(msgAt).Build()
		m.ConversationID = cID
		m.SenderID = sql.NullInt64{Int64: alicePart, Valid: true}
		m.Snippet = sql.NullString{String: "See you tomorrow", Valid: true}
		msgID, err := fresh.Store.UpsertMessage(m)
		require.NoError(err)
		require.NoError(fresh.Store.ReplaceMessageRecipients(msgID, "from", []int64{alicePart}, []string{"Alice TZ"}))

		// Timed meeting tonight at 2026-10-22 22:00 EDT (2026-10-23T02:00:00Z).
		lateStart := time.Date(2026, 10, 23, 2, 0, 0, 0, time.UTC)
		lateRaw := fmt.Sprintf(`{"id":"evt-tz-late","status":"confirmed","start":{"dateTime":%q,"timeZone":"UTC"},"end":{"dateTime":%q,"timeZone":"UTC"}}`,
			lateStart.Format(time.RFC3339), lateStart.Add(30*time.Minute).Format(time.RFC3339))
		_, err = fresh.Store.PersistMessage(&store.MessagePersistData{
			Message:      &store.Message{SourceID: calSrc.ID, SourceMessageID: "cal-tz-late", MessageType: "calendar_event", SentAt: sql.NullTime{Time: lateStart, Valid: true}, Subject: sql.NullString{String: "Late Night Call", Valid: true}},
			Conversation: &store.ConversationPersistData{SourceConversationID: "cal-tz-late", ConversationType: "calendar", Title: "Late Night Call"},
			RawMIME:      []byte(lateRaw), RawFormat: "gcal_json",
			Metadata: &sql.NullString{String: `{"calendar_id":"owner@example.test"}`, Valid: true},
		})
		require.NoError(err)

		// All-day event on UTC calendar for 2026-10-23 (Start = 2026-10-23T00:00:00Z).
		allDayRaw := `{"id":"evt-tz-allday","status":"confirmed","start":{"date":"2026-10-23"},"end":{"date":"2026-10-24"},"attendees":[{"email":"alice-tz@example.test","displayName":"Alice TZ"}]}`
		allDayID, err := fresh.Store.PersistMessage(&store.MessagePersistData{
			Message:      &store.Message{SourceID: calSrc.ID, SourceMessageID: "cal-tz-allday", MessageType: "calendar_event", SentAt: sql.NullTime{Time: time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC), Valid: true}, Subject: sql.NullString{String: "Summit Day", Valid: true}},
			Conversation: &store.ConversationPersistData{SourceConversationID: "cal-tz-allday", ConversationType: "calendar", Title: "Summit Day"},
			RawMIME:      []byte(allDayRaw), RawFormat: "gcal_json",
			Metadata: &sql.NullString{String: `{"calendar_id":"owner@example.test"}`, Valid: true},
		})
		require.NoError(err)
		require.NoError(fresh.Store.ReplaceMessageRecipients(allDayID, "to", []int64{alicePart}, []string{"Alice TZ"}))

		proj, err := activity.NewProjector(fresh.Store, activity.Options{Timezone: "America/New_York"})
		require.NoError(err)
		_, err = proj.RunOnce(t.Context())
		require.NoError(err)

		// Clock is 2026-10-22 21:00 EDT (2026-10-23T01:00:00Z): past UTC midnight of Oct 23,
		// but still Oct 22 in America/New_York.
		nySrc := timeline.Sources{
			Store:    fresh.Store,
			Location: nyLoc,
			Clock:    func() time.Time { return time.Date(2026, 10, 23, 1, 0, 0, 0, time.UTC) },
		}

		// 1. Day view for today (Oct 22 EDT): tomorrow's all-day event must still be in Upcoming,
		// ordered after tonight's 22:00 EDT timed call, while preserving original UTC Start timestamp.
		dayTL, err := timeline.Build(t.Context(), nySrc, timeline.Request{
			Date:  "2026-10-22",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		require.Len(dayTL.Upcoming, 2)
		assert.Equal("Late Night Call", dayTL.Upcoming[0].Meeting.Title.Text)
		assert.Equal("Summit Day", dayTL.Upcoming[1].Meeting.Title.Text)
		assert.Equal(time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC), dayTL.Upcoming[1].Meeting.Start)

		// 2. Anchor view with before=0, after=0 on the all-day event must report window 2026-10-23..2026-10-23.
		anchorTL, err := timeline.Build(t.Context(), nySrc, timeline.Request{
			Around:    "evt:" + strconv.FormatInt(allDayID, 10),
			Before:    0,
			BeforeSet: true,
			After:     0,
			AfterSet:  true,
			Scope:     timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		assert.Equal(timeline.Window{From: "2026-10-23", To: "2026-10-23"}, anchorTL.Window)
		require.NotNil(anchorTL.Anchor)
		assert.Equal("2026-10-23", anchorTL.Anchor.Time.In(nyLoc).Format(time.DateOnly))
		require.Len(anchorTL.History, 1)
		assert.Equal(time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC), anchorTL.History[0].Meeting.Start)

		// 3. Unbounded relationship view with Alice: Oct 23 all-day meeting must sort newer
		// than Oct 22 21:00 EDT message and span Window 2026-10-22..2026-10-23.
		relTL, err := timeline.Build(t.Context(), nySrc, timeline.Request{
			With:  "alice-tz@example.test",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		assert.Equal(timeline.Window{From: "2026-10-22", To: "2026-10-23"}, relTL.Window)
		require.Len(relTL.History, 2)
		assert.Equal("meeting", relTL.History[0].Kind)
		assert.Equal("Summit Day", relTL.History[0].Meeting.Title.Text)
		assert.Equal(time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC), relTL.History[0].Meeting.Start)
		assert.Equal("burst", relTL.History[1].Kind)
	})

	t.Run("undated relationship view includes older completed recurring series", func(t *testing.T) {
		require, assert := require.New(t), assert.New(t)
		fresh := storetest.New(t)
		colleaguePart := fresh.EnsureParticipant("former-colleague@example.test", "Former Colleague", "example.test")
		_, _, err := fresh.Store.CreatePersonFromParticipant(colleaguePart)
		require.NoError(err)

		calSrc, err := fresh.Store.GetOrCreateSource("gcal", "owner@example.test")
		require.NoError(err)
		require.NoError(fresh.Store.UpdateSourceSyncConfig(t.Context(), calSrc.ID, `{"calendar_id":"owner@example.test","time_zone":"UTC"}`))

		// Completed 3-occurrence weekly series from March 2023 (over 3 years before clock in Oct 2026).
		seriesStart := time.Date(2023, 3, 1, 15, 0, 0, 0, time.UTC)
		seriesEnd := seriesStart.Add(30 * time.Minute)
		rawSeries := fmt.Sprintf(`{"id":"evt-old-series","status":"confirmed","start":{"dateTime":%q,"timeZone":"UTC"},"end":{"dateTime":%q,"timeZone":"UTC"},"recurrence":["RRULE:FREQ=WEEKLY;COUNT=3"],"attendees":[{"email":"former-colleague@example.test","displayName":"Former Colleague"}]}`,
			seriesStart.Format(time.RFC3339), seriesEnd.Format(time.RFC3339))
		seriesID, err := fresh.Store.PersistMessage(&store.MessagePersistData{
			Message:      &store.Message{SourceID: calSrc.ID, SourceMessageID: "cal-old-series", MessageType: "calendar_event", SentAt: sql.NullTime{Time: seriesStart, Valid: true}, Subject: sql.NullString{String: "2023 Weekly Sync", Valid: true}},
			Conversation: &store.ConversationPersistData{SourceConversationID: "cal-old-series", ConversationType: "calendar", Title: "2023 Weekly Sync"},
			RawMIME:      []byte(rawSeries), RawFormat: "gcal_json",
			Metadata: &sql.NullString{String: `{"calendar_id":"owner@example.test"}`, Valid: true},
		})
		require.NoError(err)
		require.NoError(fresh.Store.ReplaceMessageRecipients(seriesID, "to", []int64{colleaguePart}, []string{"Former Colleague"}))

		proj, err := activity.NewProjector(fresh.Store, activity.Options{Timezone: "UTC"})
		require.NoError(err)
		_, err = proj.RunOnce(t.Context())
		require.NoError(err)

		freshSrc := timeline.Sources{
			Store:    fresh.Store,
			Location: time.UTC,
			Clock:    func() time.Time { return time.Date(2026, 10, 22, 18, 0, 0, 0, time.UTC) },
		}
		tl, err := timeline.Build(t.Context(), freshSrc, timeline.Request{
			With:  "former-colleague@example.test",
			Scope: timeline.Scope{Owner: true, AllowCalendar: true},
		})
		require.NoError(err)
		require.Len(tl.History, 3, "undated relationship view must include completed recurring series older than 1 year")
		assert.Equal("2023-03-15", tl.History[0].Time.UTC().Format(time.DateOnly))
		assert.Equal("2023-03-08", tl.History[1].Time.UTC().Format(time.DateOnly))
		assert.Equal("2023-03-01", tl.History[2].Time.UTC().Format(time.DateOnly))
		assert.Equal(timeline.Window{From: "2023-03-01", To: "2023-03-15"}, tl.Window)
	})
}

func TestTimelineDefaultDayIncludesOlderMailWithRecentNote(t *testing.T) {
	f := storetest.New(t)
	day := time.Date(2026, 10, 22, 14, 0, 0, 0, time.UTC)
	f.NewMessage().WithSourceMessageID("older-mail").WithSentAt(day).Create(t, f.Store)
	projector, err := activity.NewProjector(f.Store, activity.Options{Timezone: "UTC"})
	require.NoError(t, err)
	_, err = projector.RunOnce(t.Context())
	require.NoError(t, err)
	src := timeline.Sources{Store: f.Store, Location: time.UTC}
	_, err = f.Store.CreateDailyNoteEntryContext(t.Context(), store.DailyNoteEntryInput{LocalDate: "2026-12-22", Body: "Recent note", Author: "owner"})
	require.NoError(t, err)
	src.Clock = func() time.Time { return time.Date(2026, 12, 22, 18, 0, 0, 0, time.UTC) }
	tl, err := timeline.Build(t.Context(), src, timeline.Request{Scope: timeline.Scope{Owner: true}})
	require.NoError(t, err)
	assert.Equal(t, timeline.Window{From: "2026-12-21", To: "2026-12-22"}, tl.Window)
	require.Len(t, tl.Days, 1)
	assert.Len(t, tl.Days[0].Notes, 1)
	require.NotEmpty(t, tl.History)
	assert.Equal(t, "2026-10-22", tl.History[0].Time.Format(time.DateOnly))
	previous, err := timeline.Build(t.Context(), src, timeline.Request{Date: "2026-12-21", Scope: timeline.Scope{Owner: true}})
	require.NoError(t, err)
	assert.Empty(t, previous.History)
}

func TestTimelineDateAnchorUsesLocalNoonAcrossDST(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	f := storetest.New(t)
	src := timeline.Sources{
		Store:    f.Store,
		Location: ny,
		Clock:    func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) },
	}

	tests := []struct {
		name string
		date string
		want time.Time
	}{
		{name: "standard time", date: "2026-03-07", want: time.Date(2026, 3, 7, 17, 0, 0, 0, time.UTC)},
		{name: "spring forward", date: "2026-03-08", want: time.Date(2026, 3, 8, 16, 0, 0, 0, time.UTC)},
		{name: "fall back", date: "2026-11-01", want: time.Date(2026, 11, 1, 17, 0, 0, 0, time.UTC)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tl, err := timeline.Build(t.Context(), src, timeline.Request{
				Around:    tc.date,
				Before:    0,
				BeforeSet: true,
				After:     0,
				AfterSet:  true,
				Scope:     timeline.Scope{Owner: true},
			})
			require.NoError(t, err)
			require.NotNil(t, tl.Anchor)
			assert.Equal(t, tc.want, tl.Anchor.Time.UTC())
			assert.Equal(t, "12:00", tl.Anchor.Time.In(ny).Format("15:04"))
		})
	}
}

func TestTimelineEmailCopies(t *testing.T) {
	for _, name := range []string{"rolling window", "copies only", "same timestamp", "different dates", "different subjects"} {
		t.Run(name, func(t *testing.T) {
			f := storetest.New(t)
			ctx := t.Context()
			at := time.Date(2026, 10, 22, 14, 0, 0, 0, time.UTC)
			src := timeline.Sources{Store: f.Store, Location: time.UTC, Clock: func() time.Time { return at }}
			other, err := f.Store.GetOrCreateSource("gmail", "other@example.test")
			require.NoError(t, err)
			conv, err := f.Store.EnsureConversation(ctx, other.ID, "other", "Other")
			require.NoError(t, err)
			owner := f.EnsureParticipant("owner@example.test", "Owner", "example.test")
			require.NoError(t, f.Store.AddAccountIdentity(f.Source.ID, "owner@example.test", "manual"))
			sender := f.EnsureParticipant("other@example.test", "Other", "example.test")
			alice := f.EnsureParticipant("alice@example.test", "Alice", "example.test")
			person, _, err := f.Store.CreatePersonFromParticipant(alice)
			require.NoError(t, err)
			insert := func(source, thread int64, key string, when time.Time, sent bool) int64 {
				m := storetest.NewMessage(source, thread).WithSentAt(when).WithIsFromMe(sent).Build()
				m.SenderID = sql.NullInt64{Int64: sender, Valid: true}
				if name == "different subjects" && source == other.ID {
					m.Subject = sql.NullString{String: "Another scan", Valid: true}
				}
				m.RFC822MessageID = sql.NullString{String: key, Valid: true}
				id, err := f.Store.UpsertMessage(m)
				require.NoError(t, err)
				require.NoError(t, f.Store.ReplaceMessageRecipients(id, "from", []int64{sender}, []string{"Other"}))
				require.NoError(t, f.Store.ReplaceMessageRecipients(id, "to", []int64{owner, alice}, []string{"Owner", "Alice"}))
				return id
			}
			projector, err := activity.NewProjector(f.Store, activity.Options{Timezone: "UTC"})
			require.NoError(t, err)
			project := func() {
				_, err := projector.RunOnce(ctx)
				require.NoError(t, err)
			}
			first := insert(f.Source.ID, f.ConvID, "<a@example.test>", at, false)
			around := func(id int64) timeline.Request { return timeline.Request{Around: fmt.Sprintf("msg:%d", id)} }
			day := timeline.Request{Date: "2026-10-22"}
			scoped := func(req timeline.Request) string {
				tl, err := timeline.Build(sourcescope.WithSourceIDs(ctx, []int64{f.Source.ID}), src, req)
				require.NoError(t, err)
				data, err := json.Marshal(tl)
				require.NoError(t, err)
				return string(data)
			}
			build := func(req timeline.Request) *timeline.Timeline {
				req.Scope.Owner = true
				tl, err := timeline.Build(ctx, src, req)
				require.NoError(t, err)
				return tl
			}
			var beforeDay, beforeAnchor string
			var neighbour int64
			switch name {
			case "rolling window":
				insert(other.ID, conv, "a@example.test", at, true)
				insert(f.Source.ID, f.ConvID, "b@example.test", at.Add(time.Minute), false)
				insert(other.ID, conv, "c@example.test", at.Add(2*time.Minute), true)
				insert(other.ID, conv, "older@example.test", at.Add(-24*time.Hour), true)
				project()
				req := timeline.Request{With: fmt.Sprintf("person:%d", person.ID), Days: 2}
				before := build(req).History
				require.Len(t, before, 3)
				at = at.AddDate(0, 0, 1)
				after := build(req).History
				require.Len(t, after, 2)
				for i, entry := range after {
					assert.Equal(t, before[i].Ref, entry.Ref)
					assert.Equal(t, before[i].Revision, entry.Revision)
				}
				return
			case "copies only":
				project()
				beforeDay, beforeAnchor = scoped(day), scoped(around(first))
				assert.NotContains(t, beforeDay, `"copies"`)
				assert.NotContains(t, beforeAnchor, `"copies"`)
			case "same timestamp":
				neighbour = insert(f.Source.ID, f.ConvID, "b@example.test", at, false)
			}
			when := at
			if name == "different dates" {
				when = at.Add(-24 * time.Hour)
			}
			second := insert(other.ID, conv, "a@example.test", when, true)
			project()
			if name == "copies only" {
				assert.JSONEq(t, beforeDay, scoped(day))
				assert.JSONEq(t, beforeAnchor, scoped(around(first)))
				check := func(entries []timeline.Entry) {
					require.Len(t, entries, 1)
					b := entries[0].Burst
					require.NotNil(t, b)
					assert.Equal(t, 1, b.MessageCount)
					assert.Equal(t, 2, b.Copies)
					assert.Equal(t, 1, b.Outbound)
					assert.Zero(t, b.Inbound)
				}
				days := build(day).Days
				require.Len(t, days, 1)
				check(days[0].Bursts)
				relationship := timeline.Request{With: fmt.Sprintf("person:%d", person.ID)}
				check(build(relationship).History)
				for _, id := range []int64{first, second} {
					history := build(around(id)).History
					require.Len(t, history, 1)
					require.NotNil(t, history[0].Message)
					assert.Equal(t, 2, history[0].Message.Copies)
					assert.Equal(t, "outbound", history[0].Message.Direction)
				}
				return
			}
			if neighbour == 0 {
				check := func(entries []timeline.Entry) {
					var ids []string
					for _, e := range entries {
						if e.Anchor {
							require.NotNil(t, e.Message)
							assert.Zero(t, e.Message.Copies)
							ids = append(ids, e.Ref)
						} else {
							require.NotNil(t, e.Burst)
							assert.Equal(t, 1, e.Burst.MessageCount)
							assert.Zero(t, e.Burst.Copies)
							ids = append(ids, e.AnchorRef)
						}
					}
					assert.ElementsMatch(t, []string{around(first).Around, around(second).Around}, ids)
				}
				var bursts []timeline.Entry
				for _, d := range build(timeline.Request{From: "2026-10-21", To: "2026-10-22"}).Days {
					bursts = append(bursts, d.Bursts...)
				}
				check(bursts)
				check(build(timeline.Request{With: fmt.Sprintf("person:%d", person.ID)}).History)
				check(build(around(first)).History)
				check(build(around(second)).History)
				return
			}
			for _, id := range []int64{first, second, neighbour} {
				history := build(around(id)).History
				require.Len(t, history, 2)
				for _, entry := range history {
					if entry.Anchor {
						assert.Equal(t, around(id).Around, entry.Ref)
						continue
					}
					require.NotNil(t, entry.Burst)
					if id == neighbour {
						assert.Equal(t, 2, entry.Burst.Copies)
					} else {
						assert.Equal(t, neighbour, entry.Burst.AnchorMessageID)
					}
				}
			}
		})
	}
}

func TestTimelineCalls(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	at := time.Date(2024, 1, 10, 8, 0, 0, 0, time.UTC)
	src := timeline.Sources{Store: f.Store, Location: time.UTC, Clock: func() time.Time { return at }}
	const owner = "+15550000001"
	const phone = "+15550000008"
	sms, err := f.Store.GetOrCreateSource(synctechsms.SourceType, owner)
	require.NoError(t, err)
	require.NoError(t, f.Store.AddAccountIdentity(sms.ID, owner, "manual"))
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "sms.xml", []byte(fmt.Sprintf(`<smses count="1"><sms address="%s" contact_name="Alice" date="%d" type="1" body="Hello" read="1" status="-1"/></smses>`, phone, at.UnixMilli())))
	testutil.WriteFile(t, dir, "calls.xml", []byte(fmt.Sprintf(`<calls count="2">
 <call number="%s" contact_name="Alice" duration="1200" date="%d" type="2" presentation="1"/>
 <call number="%s" contact_name="Alice" duration="0" date="%d" type="3" presentation="1"/>
 </calls>`, phone, at.Add(time.Minute).UnixMilli(), phone, at.Add(2*time.Minute).UnixMilli())))
	_, err = synctechsms.NewImporter(f.Store, synctechsms.ImportOptions{OwnerPhone: owner, IncludeSMS: true, IncludeCalls: true}).ImportPath(ctx, dir)
	require.NoError(t, err)
	projector, err := activity.NewProjector(f.Store, activity.Options{Timezone: "UTC"})
	require.NoError(t, err)
	project := func() { _, err := projector.RunOnce(ctx); require.NoError(t, err) }
	project()
	day := timeline.Request{Date: "2024-01-10"}
	scoped := func() string {
		tl, err := timeline.Build(sourcescope.WithSourceIDs(ctx, []int64{sms.ID}), src, day)
		require.NoError(t, err)
		data, err := json.Marshal(tl)
		require.NoError(t, err)
		return string(data)
	}
	before := scoped()
	dir = t.TempDir()
	testutil.WriteFile(t, dir, "Phones.vcf", []byte("BEGIN:VCARD\nVERSION:3.0\nitem1.TEL:+15550000000\nitem1.X-ABLabel:Google Voice\nEND:VCARD\n"))
	const duration = `<abbr class="duration" title="PT45S">(00:00:45)</abbr>`
	for i, call := range []struct{ kind, name, duration string }{
		{"Received", "Alice", duration},
		{"Missed", "Alice", duration},
		{"Voicemail", "", ""},
		{"Missed", "", ""},
	} {
		stamp := at.Add(time.Duration(i+3) * time.Minute)
		path := fmt.Sprintf("Calls/%s - %s - %s.html", phone, call.kind, stamp.Format("2006-01-02T15_04_05Z"))
		testutil.WriteFile(t, dir, path, []byte(fmt.Sprintf(`<html><head><title>%s</title></head>
 <body><div class="haudio"><div class="contributor vcard"><a class="tel" href="tel:%s"><span class="fn">%s</span></a></div>
 <abbr class="published" title="%s">Jan 10</abbr>%s</div></body></html>`, call.kind, phone, call.name, stamp.Format("2006-01-02T15:04:05.000-07:00"), call.duration)))
	}
	client, err := gvoice.NewClient(dir)
	require.NoError(t, err)
	voice, err := f.Store.GetOrCreateSource("google_voice", client.Identifier())
	require.NoError(t, err)
	require.NoError(t, f.Store.AddAccountIdentity(voice.ID, client.Identifier(), "manual"))
	_, err = client.Import(ctx, f.Store, voice.ID)
	require.NoError(t, err)
	project()
	assert.JSONEq(t, before, scoped())
	build := func(req timeline.Request) *timeline.Timeline {
		req.Scope.Owner = true
		tl, err := timeline.Build(ctx, src, req)
		require.NoError(t, err)
		return tl
	}
	rows := build(day).Days[0].Bursts
	require.Len(t, rows, 7)

	checkCalls := func(entries []timeline.Entry) {
		require.Len(t, entries, 7)
		for i, want := range []struct {
			outcome, direction string
			seconds            int
		}{
			{"missed", "inbound", 0}, {"voicemail", "inbound", 0},
			{"missed", "inbound", 0}, {"answered", "inbound", 45},
			{"missed", "inbound", 0}, {"answered", "outbound", 1200},
		} {
			e := entries[i]
			require.Equal(t, "call", e.Kind)
			require.NotNil(t, e.Call)
			assert.Equal(t, want.outcome, e.Call.Outcome)
			assert.Equal(t, want.direction, e.Call.Direction)
			assert.Equal(t, want.seconds, e.Call.ConnectedSeconds)
			assert.Equal(t, e.Ref, e.AnchorRef)
			assert.Len(t, e.Open, 2)
			require.Len(t, e.Call.People, 1)
			assert.True(t, at.Add(time.Duration(6-i)*time.Minute).Equal(e.Time))
		}
		require.NotNil(t, entries[6].Burst)
		assert.Equal(t, 1, entries[6].Burst.MessageCount)
		assert.Equal(t, 1, entries[6].Burst.Inbound)
	}
	checkCalls(rows)
	for _, i := range []int{5, 6} {
		around := build(timeline.Request{Around: rows[i].AnchorRef, After: 6, AfterSet: true})
		require.Len(t, around.History, 7)
		assert.True(t, around.History[6-i].Anchor)
		assert.Equal(t, rows[5].Call, around.History[1].Call)
	}
	id := rows[5].Call.People[0].ParticipantID
	checkCalls(build(timeline.Request{With: fmt.Sprintf("participant:%d", id)}).History)
	person, _, err := f.Store.CreatePersonFromParticipant(id)
	require.NoError(t, err)
	project()
	checkCalls(build(timeline.Request{With: fmt.Sprintf("person:%d", person.ID)}).History)
}

func TestTimelineAnchorMeetingLaterDayNotes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		hour     int
		raw      string
		noteDate string
	}{
		{
			name:     "overnight",
			hour:     23,
			raw:      `{"id":"overnight","status":"confirmed","start":{"dateTime":"2026-10-20T23:00:00Z"},"end":{"dateTime":"2026-10-21T01:00:00Z"}}`,
			noteDate: "2026-10-21",
		},
		{
			name:     "all-day",
			raw:      `{"id":"offsite","status":"confirmed","start":{"date":"2026-10-20"},"end":{"date":"2026-10-24"}}`,
			noteDate: "2026-10-23",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := storetest.New(t)
			calSrc, err := f.Store.GetOrCreateSource("gcal", "owner@example.test")
			require.NoError(t, err)
			require.NoError(t, f.Store.UpdateSourceSyncConfig(t.Context(), calSrc.ID, `{"calendar_id":"owner@example.test","time_zone":"UTC"}`))
			_, err = f.Store.PersistMessage(&store.MessagePersistData{
				Message: &store.Message{
					SourceID:        calSrc.ID,
					SourceMessageID: tc.name,
					MessageType:     "calendar_event",
					SentAt:          sql.NullTime{Time: time.Date(2026, 10, 20, tc.hour, 0, 0, 0, time.UTC), Valid: true},
					Subject:         sql.NullString{String: tc.name, Valid: true},
				},
				Conversation: &store.ConversationPersistData{
					SourceConversationID: tc.name, ConversationType: "calendar", Title: tc.name,
				},
				RawMIME:   []byte(tc.raw),
				RawFormat: "gcal_json",
				Metadata:  &sql.NullString{String: `{"calendar_id":"owner@example.test"}`, Valid: true},
			})
			require.NoError(t, err)
			_, err = f.Store.CreateDailyNoteEntryContext(t.Context(), store.DailyNoteEntryInput{
				LocalDate: tc.noteDate, Body: tc.noteDate, Author: "owner",
			})
			require.NoError(t, err)

			tl, err := timeline.Build(t.Context(), timeline.Sources{Store: f.Store, Location: time.UTC}, timeline.Request{
				Around: "2026-10-20", Scope: timeline.Scope{Owner: true, AllowCalendar: true},
			})
			require.NoError(t, err)
			var bodies []string
			var meetings int
			for _, entry := range tl.History {
				if entry.Meeting != nil {
					meetings++
				}
				if entry.Note != nil {
					bodies = append(bodies, entry.Note.Body.Text)
				}
			}
			require.Equal(t, 1, meetings)
			assert.Equal(t, []string{tc.noteDate}, bodies)
		})
	}
}

var copyStart = time.Date(2026, 10, 22, 14, 0, 0, 0, time.UTC)

func addCalendarCopy(t *testing.T, f *storetest.Fixture, account, uid, status string, start time.Time, extra string) string {
	t.Helper()
	return addCalendarEvent(t, f, account, account, account+"-"+uid, uid, uid, status, start, graceAttendees+extra)
}

const graceAttendees = `,"attendees":[{"email":"grace@example.test"}]`

// addCalendarEvent lets account archive an event of a calendar it shares.
func addCalendarEvent(t *testing.T, f *storetest.Fixture, account, calendar, key, uid, title, status string, start time.Time, extra string) string {
	t.Helper()
	cal, err := f.Store.GetOrCreateSource("gcal", account)
	require.NoError(t, err)
	require.NoError(t, f.Store.UpdateSourceSyncConfig(t.Context(), cal.ID, fmt.Sprintf(`{"calendar_id":%q}`, calendar)))
	raw := fmt.Sprintf(`{"id":%q,"iCalUID":%q,"status":%q,"start":{"dateTime":%q,"timeZone":"UTC"},"end":{"dateTime":%q,"timeZone":"UTC"}%s}`, key, uid, status, start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339), extra)
	if start.IsZero() {
		raw = fmt.Sprintf(`{"id":%q,"iCalUID":%q,"status":%q}`, key, uid, status)
	}
	id, err := f.Store.PersistMessage(&store.MessagePersistData{
		Message:      &store.Message{SourceID: cal.ID, SourceMessageID: key, MessageType: "calendar_event", SentAt: sql.NullTime{Time: start, Valid: true}, Subject: sql.NullString{String: title, Valid: true}},
		Conversation: &store.ConversationPersistData{SourceConversationID: key, ConversationType: "calendar", Title: title},
		RawMIME:      []byte(raw), RawFormat: "gcal_json", Metadata: &sql.NullString{String: fmt.Sprintf(`{"calendar_id":%q}`, calendar), Valid: true},
	})
	require.NoError(t, err)
	grace := f.EnsureParticipant("grace@example.test", "Grace", "example.test")
	require.NoError(t, f.Store.ReplaceMessageRecipients(id, "to", []int64{grace}, []string{"Grace"}))
	return fmt.Sprintf("evt:%d", id)
}

func projectedSources(t *testing.T, f *storetest.Fixture, now time.Time) timeline.Sources {
	t.Helper()
	projector, err := activity.NewProjector(f.Store, activity.Options{Timezone: "UTC"})
	require.NoError(t, err)
	_, err = projector.RunOnce(t.Context())
	require.NoError(t, err)
	cfg := config.NewDefaultConfig()
	cfg.Data.DataDir = t.TempDir()
	src, err := timeline.NewStoreSources(f.Store, cfg)
	require.NoError(t, err)
	src.Clock = func() time.Time { return now }
	return src
}

func copySources(t *testing.T, f *storetest.Fixture) timeline.Sources {
	t.Helper()
	return projectedSources(t, f, copyStart.Add(-time.Hour))
}

func addTranscript(t *testing.T, f *storetest.Fixture, raw string) int64 {
	t.Helper()
	return addNamedTranscript(t, f, "notes", raw)
}

func addNamedTranscript(t *testing.T, f *storetest.Fixture, key, raw string) int64 {
	t.Helper()
	tr, err := f.Store.GetOrCreateSource("granola", "owner@example.test")
	require.NoError(t, err)
	id, err := f.Store.PersistMessage(&store.MessagePersistData{
		Message:      &store.Message{SourceID: tr.ID, SourceMessageID: key, MessageType: "meeting_transcript", SentAt: sql.NullTime{Time: copyStart, Valid: true}, Subject: sql.NullString{String: "Notes", Valid: true}},
		Conversation: &store.ConversationPersistData{SourceConversationID: "notes", ConversationType: "meeting", Title: "Notes"},
		RawMIME:      []byte(raw), RawFormat: "granola_json",
	})
	require.NoError(t, err)
	return id
}

func addLinkedTranscript(t *testing.T, f *storetest.Fixture, ref string) int64 {
	t.Helper()
	id := addTranscript(t, f, `{"summary_text":"Notes"}`)
	ev, err := store.ParseMeetingLinkRef(ref)
	require.NoError(t, err)
	msg, err := store.ParseMeetingLinkRef(fmt.Sprintf("msg:%d", id))
	require.NoError(t, err)
	_, err = f.Store.DecideMeetingLinkContext(t.Context(), ev, msg, "link")
	require.NoError(t, err)
	return id
}

func TestTimelineMeetingCopiesWithCap(t *testing.T) {
	for _, n := range []int{11, 21} {
		f := storetest.New(t)
		for i := range n {
			for _, acct := range []string{"work@example.test", "home@example.test"} {
				addCalendarCopy(t, f, acct, fmt.Sprintf("s%d", i), "confirmed", copyStart.Add(time.Duration(i)*time.Hour), "")
			}
		}
		tl, err := timeline.Build(t.Context(), copySources(t, f), timeline.Request{With: "grace@example.test", Scope: timeline.Scope{Owner: true}})
		require.NoError(t, err)
		assert.Len(t, tl.History, min(n, 20))
		assert.Equal(t, n > 20, tl.Truncated)
	}
}

// Two listed copies that match only through an unlisted one must not leave the
// meeting that then moves onto the page without its transcript.
func TestTimelineMeetingCopiesBridged(t *testing.T) {
	for _, bridgeHour := range []int{48, -1} {
		t.Run(fmt.Sprintf("bridge at hour %d", bridgeHour), func(t *testing.T) {
			bridgeIndex, oldestIndex := 0, 19
			if bridgeHour < 0 {
				// Both live copies straddle the cap after 19 newer meetings.
				bridgeIndex, oldestIndex = 19, 18
			}
			f := storetest.New(t)
			at := func(h int) time.Time { return copyStart.Add(time.Duration(h) * time.Hour) }
			oldest := addCalendarCopy(t, f, "work@example.test", "oldest", "confirmed", at(0), "")
			for i := 1; i <= 18; i++ {
				addCalendarCopy(t, f, "work@example.test", fmt.Sprintf("s%d", i), "confirmed", at(i), "")
			}
			// The cancelled copy shares a UID with one and an event ID with the other.
			byUID := addCalendarCopy(t, f, "work@example.test", "sync", "confirmed", at(bridgeHour), "")
			addCalendarCopy(t, f, "home@example.test", "sync", "cancelled", at(bridgeHour), "")
			addCalendarEvent(t, f, "delegate@example.test", "home@example.test", "home@example.test-sync", "reissued", "reissued", "confirmed", at(bridgeHour), graceAttendees)
			id := addTranscript(t, f, `{"owner":{"email":"work@example.test"},"calendar_event":{"calendar_event_id":"work@example.test-oldest"},"summary_text":"Notes"}`)

			tl, err := timeline.Build(t.Context(), copySources(t, f), timeline.Request{With: "grace@example.test", Scope: timeline.Scope{Owner: true}})
			require.NoError(t, err)
			require.Len(t, tl.History, 20)
			assert.Equal(t, byUID, tl.History[bridgeIndex].Ref)
			assert.Equal(t, oldest, tl.History[oldestIndex].Ref)
			assert.Equal(t, []int64{id}, tl.History[oldestIndex].Meeting.LinkedTranscriptIDs)
			assert.False(t, tl.Truncated)
		})
	}
}

func TestTimelineMeetingCopiesDeletedTranscript(t *testing.T) {
	f := storetest.New(t)
	const account = "work@example.test"
	ref := addCalendarCopy(t, f, account, "sync", "confirmed", copyStart, "")
	id := addLinkedTranscript(t, f, ref)
	cal, err := f.Store.GetOrCreateSource("gcal", account)
	require.NoError(t, err)
	require.NoError(t, f.Store.MarkMessageDeletedContext(t.Context(), cal.ID, account+"-sync"))
	src := copySources(t, f)
	for _, req := range []timeline.Request{{Date: "2026-10-22"}, {Around: copyStart.Format(time.RFC3339)}} {
		req.Scope = timeline.Scope{Owner: true, AllowCalendar: true}
		tl, err := timeline.Build(t.Context(), src, req)
		require.NoError(t, err)
		entries := tl.History
		if req.Date != "" {
			entries = tl.Days[0].Meetings
		}
		require.Len(t, entries, 1)
		assert.Equal(t, fmt.Sprintf("msg:%d", id), entries[0].Ref)
	}
}

func TestTimelineMeetingCopies(t *testing.T) {
	f := storetest.New(t)
	first := addCalendarCopy(t, f, "work@example.test", "sync", "confirmed", copyStart, "")
	second := addCalendarCopy(t, f, "home@example.test", "sync", "confirmed", copyStart, "")
	id := addLinkedTranscript(t, f, second)
	src := copySources(t, f)
	check := func(t *testing.T, entries []timeline.Entry, want string) {
		t.Helper()
		if assert.Len(t, entries, 1) {
			assert.Equal(t, want, entries[0].Ref)
			assert.Equal(t, []int64{id}, entries[0].Meeting.LinkedTranscriptIDs)
		}
	}
	for _, req := range []timeline.Request{{Date: "2026-10-22"}, {With: "grace@example.test"}, {Around: copyStart.Format(time.RFC3339)}, {Around: first}, {Around: second}} {
		req.Scope = timeline.Scope{Owner: true, AllowCalendar: true}
		tl, err := timeline.Build(t.Context(), src, req)
		require.NoError(t, err)
		if req.Date != "" {
			check(t, tl.Days[0].Meetings, first)
			check(t, tl.Upcoming, first)
		} else if req.Around == second {
			check(t, tl.History, second)
		} else {
			check(t, tl.History, first)
		}
	}

	// A recording can span distinct meetings. The earlier meeting has the
	// lower ID, so it would win if the recording also merged their copies.
	t.Run("shared recording", func(t *testing.T) {
		next := copyStart.AddDate(0, 0, 1)
		cancelled := addCalendarCopy(t, f, "work@example.test", "followup", "cancelled", next, "")
		live := addCalendarCopy(t, f, "home@example.test", "followup", "confirmed", next, "")
		ev, err := store.ParseMeetingLinkRef(live)
		require.NoError(t, err)
		msg, err := store.ParseMeetingLinkRef(fmt.Sprintf("msg:%d", id))
		require.NoError(t, err)
		_, err = f.Store.DecideMeetingLinkContext(t.Context(), ev, msg, "link")
		require.NoError(t, err)

		src := copySources(t, f)
		scope := timeline.Scope{Owner: true, AllowCalendar: true}
		both := func(entries []timeline.Entry) {
			t.Helper()
			var refs []string
			for _, e := range entries {
				refs = append(refs, e.Ref)
				assert.Equal(t, []int64{id}, e.Meeting.LinkedTranscriptIDs)
			}
			assert.ElementsMatch(t, []string{first, live}, refs)
		}
		tl, err := timeline.Build(t.Context(), src, timeline.Request{From: "2026-10-22", To: "2026-10-23", Scope: scope})
		require.NoError(t, err)
		if assert.Len(t, tl.Days, 2) {
			check(t, tl.Days[0].Meetings, live)
			check(t, tl.Days[1].Meetings, first)
		}
		both(tl.Upcoming)

		with, err := timeline.Build(t.Context(), src, timeline.Request{With: "grace@example.test", Scope: scope})
		require.NoError(t, err)
		both(with.History)

		around, err := timeline.Build(t.Context(), src, timeline.Request{Around: cancelled, BeforeSet: true, AfterSet: true, Scope: scope})
		require.NoError(t, err)
		check(t, around.History, live)
	})
}

func TestTimelineMeetingCopiesUpcoming(t *testing.T) {
	f := storetest.New(t)
	for i := range 10 {
		addCalendarCopy(t, f, "work@example.test", fmt.Sprintf("sync%d", i), "confirmed", copyStart.Add(time.Duration(i)*time.Hour), "")
	}
	addCalendarCopy(t, f, "home@example.test", "sync0", "confirmed", copyStart, "")
	tl, err := timeline.Build(t.Context(), copySources(t, f), timeline.Request{Date: "2026-10-22", Scope: timeline.Scope{Owner: true}})
	require.NoError(t, err)
	require.Len(t, tl.Upcoming, 10)
	assert.False(t, tl.Truncated)
	for i, e := range tl.Upcoming {
		assert.Equal(t, fmt.Sprintf("sync%d", i), e.Meeting.Title.Text)
	}
}

func TestTimelineMeetingCopiesSeparate(t *testing.T) {
	f := storetest.New(t)
	a := addCalendarCopy(t, f, "work@example.test", "sync", "confirmed", copyStart, "")
	b := addCalendarCopy(t, f, "home@example.test", "sync", "confirmed", copyStart, "")
	c := addCalendarCopy(t, f, "work@example.test", "other", "confirmed", copyStart, "")
	left, err := store.ParseMeetingLinkRef(a)
	require.NoError(t, err)
	right, err := store.ParseMeetingLinkRef(b)
	require.NoError(t, err)
	_, err = f.Store.DecideMeetingLinkContext(t.Context(), left, right, "unlink")
	require.NoError(t, err)
	tl, err := timeline.Build(t.Context(), copySources(t, f), timeline.Request{Date: "2026-10-22", Scope: timeline.Scope{Owner: true}})
	require.NoError(t, err)
	var refs []string
	for _, e := range tl.Days[0].Meetings {
		refs = append(refs, e.Ref)
	}
	assert.ElementsMatch(t, []string{a, b, c}, refs)
}

func TestTimelineMeetingCopiesCancelled(t *testing.T) {
	f := storetest.New(t)
	cancelled := addCalendarCopy(t, f, "work@example.test", "sync", "cancelled", copyStart, "")
	live := addCalendarCopy(t, f, "home@example.test", "sync", "confirmed", copyStart, "")
	src := copySources(t, f)
	src.MaskCalendarOccurrences = func(_ context.Context, occs []store.CalendarOccurrence) error {
		for i := range occs {
			occs[i].Subject = "masked"
		}
		return nil
	}
	for _, req := range []timeline.Request{{Date: "2026-10-22"}, {Around: copyStart.Format(time.RFC3339)}, {Around: cancelled}} {
		req.Scope = timeline.Scope{Owner: true, AllowCalendar: true}
		tl, err := timeline.Build(t.Context(), src, req)
		require.NoError(t, err)
		entries := tl.History
		if req.Date != "" {
			entries = tl.Days[0].Meetings
			require.Len(t, tl.Upcoming, 1)
			assert.Equal(t, live, tl.Upcoming[0].Ref)
		}
		require.Len(t, entries, 1)
		assert.Equal(t, live, entries[0].Ref)
		if req.Around == cancelled {
			assert.Equal(t, cancelled, tl.Anchor.Ref)
			assert.True(t, entries[0].Anchor)
			assert.Equal(t, "masked", entries[0].Meeting.Title.Text)
		}
	}

	t.Run("untimed live copy", func(t *testing.T) {
		f := storetest.New(t)
		cancelled := addCalendarCopy(t, f, "work@example.test", "sync", "cancelled", copyStart, "")
		untimed := addCalendarCopy(t, f, "home@example.test", "sync", "confirmed", time.Time{}, "")
		left, err := store.ParseMeetingLinkRef(cancelled)
		require.NoError(t, err)
		right, err := store.ParseMeetingLinkRef(untimed)
		require.NoError(t, err)
		_, err = f.Store.DecideMeetingLinkContext(t.Context(), left, right, "link")
		require.NoError(t, err)

		tl, err := timeline.Build(t.Context(), copySources(t, f), timeline.Request{Around: cancelled, BeforeSet: true, AfterSet: true, Scope: timeline.Scope{Owner: true, AllowCalendar: true}})
		require.NoError(t, err)
		require.Len(t, tl.History, 1)
		assert.Equal(t, cancelled, tl.History[0].Ref)
		assert.Equal(t, copyStart, tl.History[0].Time)
	})
}

func TestTimelineMeetingCopiesScope(t *testing.T) {
	f := storetest.New(t)
	// The lower ID wins for the owner. Its organizer and title are private.
	hidden := addCalendarEvent(t, f, "work@example.test", "work@example.test", "work-sync", "sync", "Private sync", "confirmed", copyStart,
		`,"organizer":{"email":"private@example.test"},"attendees":[{"email":"grace@example.test","displayName":"Private Grace +15550100"},{"email":"guest@example.test"}]`)
	visible := addCalendarCopy(t, f, "home@example.test", "sync", "confirmed", copyStart, "")
	cancelled := addCalendarCopy(t, f, "home@example.test", "other", "cancelled", copyStart, "")
	addCalendarCopy(t, f, "work@example.test", "other", "confirmed", copyStart, "")
	transcript := addLinkedTranscript(t, f, visible)
	home, err := f.Store.GetOrCreateSource("gcal", "home@example.test")
	require.NoError(t, err)
	grace := f.EnsureParticipant("grace@example.test", "Grace", "example.test")
	require.NoError(t, f.Store.ReplaceMessageRecipients(transcript, "to", []int64{grace}, []string{"Private Grace"}))
	_, err = f.Store.DB().ExecContext(t.Context(), f.Store.Rebind(
		`UPDATE participants SET display_name = 'Private Grace', phone_number = '+15550100' WHERE id = ?`), grace)
	require.NoError(t, err)
	profile, _, err := f.Store.CreatePersonFromParticipantWithDisplayNameContext(t.Context(), grace, new("Saved Grace"))
	require.NoError(t, err)
	const date = "2026-10-22"
	_, err = f.Store.CreateDailyNoteEntryContext(t.Context(), store.DailyNoteEntryInput{
		LocalDate: date, Body: "Private note", Author: "owner", PersonIDs: []int64{profile.ID},
	})
	require.NoError(t, err)
	src := copySources(t, f)
	owner, err := timeline.Build(t.Context(), src, timeline.Request{Date: date, Scope: timeline.Scope{Owner: true, AllowCalendar: true}})
	require.NoError(t, err)
	require.Len(t, owner.Upcoming, 2)
	require.Equal(t, hidden, owner.Upcoming[0].Ref)
	require.Equal(t, "Private sync", owner.Upcoming[0].Meeting.Title.Text)
	require.Contains(t, owner.Upcoming[0].Meeting.Attendees, timeline.Person{Name: "private@example.test", Address: "private@example.test"})
	require.Equal(t, []int64{transcript}, owner.Upcoming[0].Meeting.LinkedTranscriptIDs)

	ctx := sourcescope.WithSourceIDs(t.Context(), []int64{home.ID})
	scope := timeline.Scope{AllowCalendar: true, OpenTools: []string{"get_meeting_record", "get_message"}}
	check := func(entries []timeline.Entry) {
		t.Helper()
		require.Len(t, entries, 1)
		e := entries[0]
		assert.Equal(t, visible, e.Ref)
		require.NotNil(t, e.Meeting)
		assert.Equal(t, "sync", e.Meeting.Title.Text)
		assert.Equal(t, []timeline.Person{{Name: "grace@example.test", Address: "grace@example.test"}}, e.Meeting.Attendees)
		assert.Empty(t, e.Meeting.LinkedTranscriptIDs)
		assert.Equal(t, []timeline.Open{{Tool: "get_meeting_record", Args: map[string]any{"ref": visible}, Messages: new(int64(0))}}, e.Open)
	}
	day, err := timeline.Build(ctx, src, timeline.Request{Date: date, Scope: scope})
	require.NoError(t, err)
	require.Len(t, day.Days, 1)
	check(day.Days[0].Meetings)
	check(day.Upcoming)
	require.NotEmpty(t, day.Upcoming[0].Revision)
	addCalendarCopy(t, f, "work@example.test", "private", "confirmed", copyStart.Add(time.Hour), "")
	again, err := timeline.Build(ctx, copySources(t, f), timeline.Request{Date: date, Scope: scope})
	require.NoError(t, err)
	assert.Equal(t, day.Upcoming, again.Upcoming)
	assert.Equal(t, day.Days, again.Days)
	assert.Empty(t, day.Days[0].Notes)
	for _, anchor := range []string{visible, copyStart.Format(time.RFC3339)} {
		around, err := timeline.Build(ctx, src, timeline.Request{Around: anchor, Scope: scope})
		require.NoError(t, err)
		check(around.History)
		assert.Equal(t, day.Upcoming[0].Revision, around.History[0].Revision)
	}
	// A cancelled anchor cannot be replaced by a live copy outside the grant.
	around, err := timeline.Build(ctx, src, timeline.Request{Around: cancelled, BeforeSet: true, AfterSet: true, Scope: scope})
	require.NoError(t, err)
	require.Len(t, around.History, 1)
	assert.Equal(t, cancelled, around.History[0].Ref)
	_, err = timeline.Build(ctx, src, timeline.Request{Around: hidden, Scope: scope})
	require.ErrorIs(t, err, timeline.ErrUnknownReference)
	_, err = timeline.Build(ctx, src, timeline.Request{With: "grace@example.test", Scope: scope})
	require.ErrorIs(t, err, timeline.ErrForbidden)
	for _, q := range []store.TimelinePersonMeetingQuery{{ParticipantID: grace}, {PersonID: profile.ID}} {
		q.FromDate, q.ToDate, q.Location, q.Now, q.Limit = date, date, time.UTC, copyStart, 10
		page, err := f.Store.ListTimelinePersonMeetingsContext(ctx, q)
		require.NoError(t, err)
		require.Len(t, page.Meetings, 1)
		item := page.Meetings[0]
		require.NotNil(t, item.Occurrence)
		assert.Equal(t, visible, item.Occurrence.Ref)
		assert.Empty(t, item.LinkedTranscriptIDs)
		data, err := json.Marshal(item)
		require.NoError(t, err)
		for _, private := range []string{"Private", "private@example.test", "+15550100", "Saved Grace"} {
			assert.NotContains(t, string(data), private)
		}
	}
}

func TestTimelineMeetingCopiesMoved(t *testing.T) {
	f := storetest.New(t)
	mail, err := f.Store.GetOrCreateSource("mbox", "guest@example.test")
	require.NoError(t, err)
	raw := "From: organizer@example.test\r\nTo: guest@example.test\r\nSubject: Sync\r\nMIME-Version: 1.0\r\nContent-Type: text/calendar\r\n\r\n" +
		"BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//EN\r\nMETHOD:REQUEST\r\nBEGIN:VEVENT\r\nUID:sync@example.test\r\n" +
		"DTSTART:20261022T100000Z\r\nDURATION:PT1H\r\nORGANIZER:mailto:organizer@example.test\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	_, err = f.Store.PersistMessage(&store.MessagePersistData{
		Message:      &store.Message{SourceID: mail.ID, SourceMessageID: "invite", MessageType: "email", Subject: sql.NullString{String: "Sync", Valid: true}},
		Conversation: &store.ConversationPersistData{SourceConversationID: "invite", Title: "Sync"}, RawMIME: []byte(raw),
	})
	require.NoError(t, err)
	addCalendarCopy(t, f, "work@example.test", "sync@example.test", "confirmed", copyStart, `,"recurringEventId":"weekly","originalStartTime":{"dateTime":"2026-10-22T10:00:00Z"}`)
	page, err := f.Store.ListCalendarOccurrencesContext(t.Context(), copyStart.Add(-6*time.Hour), copyStart.Add(time.Hour))
	require.NoError(t, err)
	require.Len(t, page.Occurrences, 2)
	tl, err := timeline.Build(t.Context(), copySources(t, f), timeline.Request{Date: "2026-10-22", Scope: timeline.Scope{Owner: true}})
	require.NoError(t, err)
	require.Len(t, tl.Days[0].Meetings, 1)
	assert.Equal(t, copyStart, tl.Days[0].Meetings[0].Meeting.Start)
}

func TestTimelineEntryRevisions(t *testing.T) {
	f := storetest.New(t)
	alice := f.EnsureParticipant("alice@example.test", "Alice", "example.test")
	bob := f.EnsureParticipant("bob@example.test", "Bob", "example.test")
	members := []store.ConversationParticipantRef{{ParticipantID: alice}}
	require.NoError(t, f.Store.ReplaceConversationParticipants(f.ConvID, members))
	send := func(at time.Time, sender int64) int64 {
		m := f.NewMessage().WithSentAt(at).Build()
		m.SenderID = sql.NullInt64{Int64: sender, Valid: true}
		id, err := f.Store.UpsertMessage(m)
		require.NoError(t, err)
		return id
	}
	send(copyStart.Add(-24*time.Hour), alice)
	send(copyStart, alice)
	move := func(at time.Time) { addCalendarCopy(t, f, "home@example.test", "sync", "confirmed", at, "") }
	move(copyStart)
	var shown timeline.Entry
	read := func(now time.Time) []string {
		t.Helper()
		tl, err := timeline.Build(t.Context(), projectedSources(t, f, now), timeline.Request{From: "2026-10-21", To: "2026-10-22", Scope: timeline.Scope{Owner: true}})
		require.NoError(t, err)
		require.Empty(t, tl.OpenLoops)
		require.Len(t, tl.Days, 2)
		require.Len(t, tl.Days[0].Meetings, 1)
		revisions := []string{tl.Days[0].Meetings[0].Revision}
		for _, d := range tl.Days {
			require.Len(t, d.Bursts, 1)
			assert.Len(t, d.Bursts[0].Burst.People, len(members))
			revisions = append(revisions, d.Bursts[0].Revision)
		}
		shown = tl.Days[0].Bursts[0]
		for _, r := range revisions {
			assert.Regexp(t, "^[0-9a-f]{16}$", r)
		}
		return revisions
	}
	now := copyStart.Add(48 * time.Hour)
	before := read(now)
	assert.Equal(t, before, read(now.Add(24*time.Hour)))
	members = append(members, store.ConversationParticipantRef{ParticipantID: bob})
	require.NoError(t, f.Store.ReplaceConversationParticipants(f.ConvID, members))
	send(copyStart.Add(time.Hour), bob)
	after := read(now)
	assert.Equal(t, before[0], after[0])
	assert.NotEqual(t, before[1], after[1])
	assert.Equal(t, before[2], after[2])
	move(copyStart.Add(2 * time.Hour))
	moved := read(now)
	assert.NotEqual(t, after[0], moved[0])
	assert.Equal(t, after[1:], moved[1:])
	middle := send(copyStart.Add(20*time.Minute), alice)
	full, old := read(now), shown
	_, err := f.Store.DB().ExecContext(t.Context(), f.Store.Rebind("UPDATE messages SET deleted_at=CURRENT_TIMESTAMP WHERE id=?"), middle)
	require.NoError(t, err)
	send(copyStart.Add(40*time.Minute), alice)
	swapped := read(now)
	assert.Equal(t, old.Burst, shown.Burst)
	assert.Equal(t, old.AnchorRef, shown.AnchorRef)
	assert.NotEqual(t, full[1], swapped[1], "swapping a middle message must change the revision")
	assert.Equal(t, full[0], swapped[0])
	assert.Equal(t, full[2], swapped[2])

	hidden, err := f.Store.GetOrCreateSource("gmail", "hidden@example.test")
	require.NoError(t, err)
	m := f.NewMessage().WithSentAt(copyStart.Add(time.Minute)).Build()
	m.SourceID = hidden.ID
	id, err := f.Store.UpsertMessage(m)
	require.NoError(t, err)
	writeBody := func(text string) {
		t.Helper()
		require.NoError(t, f.Store.UpsertMessageBodyContext(t.Context(), id, sql.NullString{String: text, Valid: true}, sql.NullString{}))
	}
	writeBody("Private")
	ctx := sourcescope.WithSourceIDs(t.Context(), []int64{f.Source.ID})
	scoped := func() *timeline.Timeline {
		t.Helper()
		tl, err := timeline.Build(ctx, projectedSources(t, f, now), timeline.Request{Date: "2026-10-22", Scope: timeline.Scope{OpenTools: []string{"list_messages"}}})
		require.NoError(t, err)
		require.Len(t, tl.Days[0].Bursts, 1)
		return tl
	}
	visible := scoped()
	writeBody("Private edit")
	assert.Equal(t, visible, scoped())
}

func TestTimelineLoopRevision(t *testing.T) {
	f := storetest.New(t)
	ask := func(at time.Time, body string) int64 {
		return f.PersistEmail(storetest.EmailSpec{From: "alice@example.test", To: []string{storetest.OwnerAddress}, Subject: "Contract", Body: body, SentAt: at})
	}
	first := ask(copyStart, "Can you send the contract?")
	ask(copyStart.Add(time.Hour), "Can you send the invoice?")
	read := func(days int) timeline.Entry {
		t.Helper()
		tl, err := timeline.Build(t.Context(), projectedSources(t, f, copyStart.AddDate(0, 0, days)), timeline.Request{Date: "2026-10-22", Scope: timeline.Scope{Owner: true}})
		require.NoError(t, err)
		require.Len(t, tl.OpenLoops, 1)
		return tl.OpenLoops[0]
	}
	before := read(4)
	assert.NotEmpty(t, before.Revision)
	assert.Equal(t, before.Revision, read(5).Revision)
	_, err := f.Store.MarkLoopDoneContext(t.Context(), first, []store.LoopMessage{{ID: first}})
	require.NoError(t, err)
	after := read(5)
	assert.NotEqual(t, before.Loop.OwedSince, after.Loop.OwedSince)
	assert.NotEqual(t, before.Revision, after.Revision)
}

func TestTimelineMessageSizes(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	deleted := f.NewMessage().WithSentAt(copyStart.Add(-time.Hour)).Create(t, f.Store)
	hidden := f.NewMessage().WithSentAt(copyStart.Add(-2*time.Hour)).Create(t, f.Store)
	_, err := f.Store.DB().ExecContext(ctx, f.Store.Rebind("UPDATE messages SET deleted_from_source_at=CURRENT_TIMESTAMP WHERE id=?"), deleted)
	require.NoError(t, err)
	_, err = f.Store.DB().ExecContext(ctx, f.Store.Rebind("UPDATE messages SET deleted_at=CURRENT_TIMESTAMP WHERE id=?"), hidden)
	require.NoError(t, err)
	id := f.NewMessage().WithSentAt(copyStart).Create(t, f.Store)
	engine := query.NewEngine(f.Store.DB(), f.Store.IsPostgreSQL())
	filter := query.MessageFilter{ConversationID: &f.ConvID, Pagination: query.Pagination{Limit: 1}}
	for {
		page, err := engine.ListMessages(ctx, filter)
		require.NoError(t, err)
		if len(page) == 0 {
			break
		}
		filter.Pagination.Offset += len(page)
	}
	require.Equal(t, 2, filter.Pagination.Offset)
	req := timeline.Request{Date: "2026-10-22", Scope: timeline.Scope{Owner: true}}
	for _, estimate := range []any{4096, 0, nil} {
		_, err := f.Store.DB().ExecContext(ctx, f.Store.Rebind("UPDATE messages SET size_estimate=? WHERE id=?"), estimate, id)
		require.NoError(t, err)
		detail, err := engine.GetMessage(ctx, id)
		require.NoError(t, err)
		tl, err := timeline.Build(ctx, copySources(t, f), req)
		require.NoError(t, err)
		require.Len(t, tl.Days[0].Bursts, 1)
		assert.Equal(t, []timeline.Open{
			{Tool: "list_messages", Args: map[string]any{"conversation_id": f.ConvID}, Messages: new(int64(filter.Pagination.Offset))},
			{Tool: "get_message", Args: map[string]any{"id": id}, SizeEstimate: new(detail.SizeEstimate)},
		}, tl.Days[0].Bursts[0].Open)
	}

	req.Format = "markdown"
	tl, err := timeline.Build(ctx, copySources(t, f), req)
	require.NoError(t, err)
	require.Len(t, tl.Days[0].Bursts, 1)
	entry := tl.Days[0].Bursts[0]
	assert.Empty(t, entry.Revision)
	require.Len(t, entry.Open, 2)
	assert.Nil(t, entry.Open[0].Messages)
	assert.Nil(t, entry.Open[1].SizeEstimate)
}

func TestTimelineMeetingSizes(t *testing.T) {
	f := storetest.New(t)
	ref := addCalendarCopy(t, f, "home@example.test", "sync", "confirmed", copyStart, "")
	check := func(want int) map[string]string {
		t.Helper()
		tl, err := timeline.Build(t.Context(), copySources(t, f), timeline.Request{Date: "2026-10-22", Scope: timeline.Scope{Owner: true}})
		require.NoError(t, err)
		require.NotEmpty(t, tl.Days[0].Meetings)
		revisions := make(map[string]string)
		for _, e := range tl.Days[0].Meetings {
			key, err := store.ParseMeetingLinkRef(e.Ref)
			require.NoError(t, err)
			record, err := f.Store.MeetingRecordContext(t.Context(), key)
			require.NoError(t, err)
			require.Len(t, record.MessageIDs, want)
			require.NotEmpty(t, e.Open)
			assert.Equal(t, "get_meeting_record", e.Open[0].Tool)
			assert.Equal(t, new(int64(len(record.MessageIDs))), e.Open[0].Messages)
			assert.Equal(t, new(int64(len(e.Meeting.LinkedTranscriptIDs))), e.Open[0].Messages, "%s linked transcript count", e.Ref)
			revisions[e.Ref] = e.Revision
		}
		return revisions
	}
	check(0)
	addLinkedTranscript(t, f, ref)
	check(1)
	f = storetest.New(t)
	first := addTranscript(t, f, `{"summary_text":"Notes"}`)
	second := addNamedTranscript(t, f, "second", `{"summary_text":"Other notes"}`)
	before := check(1)
	require.Len(t, before, 2)
	a, err := store.ParseMeetingLinkRef(fmt.Sprintf("msg:%d", first))
	require.NoError(t, err)
	b, err := store.ParseMeetingLinkRef(fmt.Sprintf("msg:%d", second))
	require.NoError(t, err)
	_, err = f.Store.DecideMeetingLinkContext(t.Context(), a, b, "link")
	require.NoError(t, err)
	after := check(2)
	for ref, revision := range before {
		require.Contains(t, after, ref)
		assert.NotEqual(t, revision, after[ref], "linking transcripts must change %s revision", ref)
	}
}
