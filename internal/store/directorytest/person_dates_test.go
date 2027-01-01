package directorytest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestPersonDatesRoundTripPartialPrecision(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	st := storetest.New(t).Store
	ctx := t.Context()
	personID := storetest.NewPerson(t, st)
	tests := []struct {
		kind     store.PersonDateKind
		date     store.PartialDate
		property string
		raw      string
	}{
		{store.PersonDateBirthday, storetest.PartialDate(0, 4, 12), "BDAY", "--0412"},
		{store.PersonDateBirthday, storetest.PartialDate(0, 4, 0), "BDAY", "--04"},
		{store.PersonDateAnniversary, storetest.PartialDate(2014, 6, 0), "ANNIVERSARY", "2014-06"},
		{store.PersonDateDeath, storetest.PartialDate(2024, 0, 0), "DEATHDATE", "2024"},
		{store.PersonDateCustom, storetest.PartialDate(2019, 9, 30), "X-DATE", "20190930"},
	}
	for _, test := range tests {
		stored, err := st.AddPersonDateContext(ctx, personID, store.PersonDateInput{
			DateKind: test.kind, Date: test.date, OriginalValue: test.raw,
			Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceVCardImport,
				VCard: store.VCardIdentity{Property: test.property}},
		})
		require.NoError(err)
		assert.Equal(test.date, stored.Date)
	}
	profile, err := st.GetPersonProfileContext(ctx, personID)
	require.NoError(err)
	assert.Len(profile.Dates, 5)
}

func TestPersonDateDayOnlyRoundTrips(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	st := storetest.New(t).Store
	ctx := t.Context()
	personID := storetest.NewPerson(t, st)
	dayOnly := storetest.PartialDate(0, 0, 12)

	stored, err := st.AddPersonDateContext(ctx, personID, store.PersonDateInput{
		DateKind:      store.PersonDateBirthday,
		Date:          dayOnly,
		OriginalValue: "---12",
		Envelope:      store.ValueEnvelopeInput{Source: store.ProvenanceVCardImport},
	})
	require.NoError(err)
	assert.Equal(dayOnly, stored.Date)
	assert.Equal("---12", stored.Date.String())

	profile, err := st.GetPersonProfileContext(ctx, personID)
	require.NoError(err)
	require.Len(profile.Dates, 1)
	assert.Equal(dayOnly, profile.Dates[0].Date)
}

func TestPersonDateAcceptsTextValueAndCalendarScale(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	st := storetest.New(t).Store
	personID := storetest.NewPerson(t, st)
	stored, err := st.AddPersonDateContext(t.Context(), personID, store.PersonDateInput{
		DateKind: store.PersonDateBirthday, DateText: new("circa 1800"),
		CalendarScale: new("gregorian"), OriginalValue: "circa 1800",
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceVCardImport},
	})
	require.NoError(err)
	assert.True(stored.Date.IsZero())
	assert.Equal("circa 1800", *stored.DateText)
}

func TestPersonDateValidation(t *testing.T) {
	require := require.New(t)
	st := storetest.New(t).Store
	ctx := t.Context()
	personID := storetest.NewPerson(t, st)
	_, err := st.AddPersonDateContext(ctx, personID, store.PersonDateInput{
		DateKind: "graduation", Date: storetest.PartialDate(2001, 5, 1),
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.ErrorIs(err, store.ErrInvalidPersonDateKind)
	_, err = st.AddPersonDateContext(ctx, personID, store.PersonDateInput{
		DateKind: store.PersonDateBirthday,
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.ErrorIs(err, store.ErrPersonDateValueMissing)
	_, err = st.AddPersonDateContext(ctx, personID, store.PersonDateInput{
		DateKind: store.PersonDateBirthday, Date: storetest.PartialDate(1985, 2, 29),
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.ErrorIs(err, store.ErrInvalidPartialDate)
}

func TestPersonDateComponentChecksAreEnforcedBySQL(t *testing.T) {
	require := require.New(t)
	st := storetest.New(t).Store
	ctx := t.Context()
	personID := storetest.NewPerson(t, st)
	insert := "INSERT INTO person_dates " +
		"(person_id, date_kind, date_year, date_month, date_day, original_value, source, confidence) VALUES "
	for _, values := range []string{
		"(?, 'birthday', 0, 4, 12, 'x', 'user', NULL)",
		"(?, 'birthday', 1985, 13, 1, 'x', 'user', NULL)",
		"(?, 'birthday', 1985, NULL, 12, 'x', 'user', NULL)",
		"(?, 'birthday', 1985, 4, 12, 'x', 'user', 0.5)",
		"(?, 'birthday', 1985, 4, 12, 'x', 'extraction', 1.5)",
	} {
		_, err := st.DB().ExecContext(ctx, st.Rebind(insert+values), personID)
		require.Error(err, values)
	}
	for _, values := range []string{
		"(?, 'birthday', NULL, 4, 12, '--0412', 'user', NULL)",
		"(?, 'birthday', NULL, 4, NULL, '--04', 'user', NULL)",
		"(?, 'birthday', NULL, NULL, 12, '---12', 'user', NULL)",
		"(?, 'death', 2024, NULL, NULL, '2024', 'user', NULL)",
		"(?, 'birthday', 1985, 4, 12, 'x', 'system', 0.5)",
	} {
		_, err := st.DB().ExecContext(ctx, st.Rebind(insert+values), personID)
		require.NoError(err, values)
	}
}

func TestUpcomingPersonDates(t *testing.T) {
	require := require.New(t)
	st := storetest.New(t).Store
	ctx := t.Context()
	id := storetest.NewPerson(t, st)
	add := func(kind store.PersonDateKind, date store.PartialDate, source store.Provenance, scale *string) int64 {
		t.Helper()
		row, err := st.AddPersonDateContext(ctx, id, store.PersonDateInput{
			DateKind: kind, Date: date, CalendarScale: scale, Envelope: store.ValueEnvelopeInput{Source: source},
		})
		require.NoError(err)
		return row.Envelope.ID
	}
	birthday := storetest.PartialDate(2000, 2, 29)
	add(store.PersonDateBirthday, birthday, store.ProvenanceUser, nil)
	add(store.PersonDateBirthday, birthday, store.ProvenanceVCardImport, new("Gregorian"))
	death := add(store.PersonDateDeath, birthday, store.ProvenanceUser, nil)
	add(store.PersonDateCustom, birthday, store.ProvenanceUser, new("hebrew"))
	add(store.PersonDateBirthday, storetest.PartialDate(0, 2, 0), store.ProvenanceUser, nil)
	old := add(store.PersonDateAnniversary, birthday, store.ProvenanceUser, nil)
	require.NoError(st.SupersedePersonDateContext(ctx, id, old, nil))
	add(store.PersonDateAnniversary, storetest.PartialDate(0, 12, 30), store.ProvenanceUser, nil)
	add(store.PersonDateCustom, storetest.PartialDate(2030, 1, 13), store.ProvenanceUser, nil)
	add(store.PersonDateBirthday, storetest.PartialDate(0, 1, 14), store.ProvenanceUser, nil)

	got, err := st.UpcomingPersonDatesContext(ctx, time.Date(2026, 12, 30, 23, 0, 0, 0, time.UTC))
	require.NoError(err)
	require.Len(got, 1)
	assert.Equal(t, store.PersonDateCustom, got[0].DateKind)
	require.NoError(st.SupersedePersonDateContext(ctx, id, death, nil))

	for _, tc := range []struct {
		today, on string
		years     int
	}{
		{"2027-02-27", "2027-02-28", 27},
		{"2028-02-28", "2028-02-29", 28},
	} {
		now, err := time.Parse(time.DateOnly, tc.today)
		require.NoError(err)
		got, err := st.UpcomingPersonDatesContext(ctx, now)
		require.NoError(err)
		require.Len(got, 1)
		assert.Equal(t, store.PersonDateBirthday, got[0].DateKind)
		assert.Equal(t, tc.on, got[0].On)
		assert.Equal(t, &tc.years, got[0].Years)
	}
	add(store.PersonDateBirthday, storetest.PartialDate(2001, 2, 28), store.ProvenanceUser, nil)
	got, err = st.UpcomingPersonDatesContext(ctx, time.Date(2027, 2, 28, 0, 0, 0, 0, time.UTC))
	require.NoError(err)
	require.Len(got, 1)
	assert.Equal(t, "2027-02-28", got[0].On)
	assert.Nil(t, got[0].Years)

	add(store.PersonDateBirthday, storetest.PartialDate(2004, 2, 29), store.ProvenanceUser, nil)
	got, err = st.UpcomingPersonDatesContext(ctx, time.Date(2028, 2, 28, 0, 0, 0, 0, time.UTC))
	require.NoError(err)
	require.Len(got, 2)
	assert.Equal(t, new(27), got[0].Years)
	assert.Nil(t, got[1].Years)

	got, err = st.UpcomingPersonDatesContext(ctx, time.Date(2026, 12, 30, 23, 0, 0, 0, time.UTC))
	require.NoError(err)
	require.Len(got, 2)
	assert.Equal(t, "2026-12-30", got[0].On)
	assert.Zero(t, got[0].DaysUntil)
	assert.Nil(t, got[0].Years)
	assert.Equal(t, "2027-01-13", got[1].On)
	assert.Equal(t, 14, got[1].DaysUntil)
	assert.Nil(t, got[1].Years)
}

func TestUpcomingPersonDatesSameDay(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	birthday := func(email, name string, year int) *store.Person {
		t.Helper()
		p := storetest.MustPromotedPerson(ctx, t, st, email, name)
		_, err := st.AddPersonDateContext(ctx, p.ID, store.PersonDateInput{
			DateKind: store.PersonDateBirthday, Date: storetest.PartialDate(year, 3, 5),
			Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
		})
		require.NoError(t, err)
		p, err = st.GetPersonContext(ctx, p.ID)
		require.NoError(t, err)
		return p
	}
	unnamed := birthday("unnamed@example.com", "", 0)
	zed := birthday("zed@example.com", "Zed", 0)
	_, err := st.AddPersonDateContext(ctx, zed.ID, store.PersonDateInput{
		DateKind: store.PersonDateBirthday, Date: storetest.PartialDate(0, 3, 5), Label: new(""),
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.NoError(t, err)
	elise := birthday("elise@example.com", "Élise", 0)
	bob := birthday("bob@example.com", "bob", 0)
	other := birthday("other@example.com", "bob", 1990)
	_, err = st.MergePersonsContext(ctx, store.PersonMergeRequest{
		SurvivorID: bob.ID, AbsorbedID: other.ID,
		ExpectedSurvivorRevision: bob.Revision, ExpectedAbsorbedRevision: other.Revision,
		IdempotencyKey: "merge-birthdays", Actor: "test",
	})
	require.NoError(t, err)

	got, err := st.UpcomingPersonDatesContext(ctx, time.Date(2027, 3, 5, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.Len(t, got, 4)
	assert.Equal(t, []int64{bob.ID, elise.ID, zed.ID, unnamed.ID},
		[]int64{got[0].PersonID, got[1].PersonID, got[2].PersonID, got[3].PersonID})
	assert.Equal(t, new(37), got[0].Years)
	assert.Nil(t, got[2].Label)
	assert.Nil(t, got[3].DisplayName)
}
