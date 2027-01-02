package enrichmentjob

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/personenrichment"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/enrichment"
	"go.kenn.io/msgvault/internal/testutil/enrichmenttest"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestResearchProviders(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trigger personenrichment.TriggerKind
		waiting bool
		notice  string
	}{
		{"no consent", "", false, "Needs consent"},
		{"no key", "", false, "Lookups wait because there is no API key for schedule-provider. Add one in Settings > People."},
		{"bound", personenrichment.TriggerTracked, true, ""},
		{"daily limit deferred", personenrichment.TriggerManual, true, "Today's request limit is used up"},
		{"tracked", personenrichment.TriggerTracked, false, ""},
		{"future refresh", personenrichment.TriggerRefresh, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := storetest.New(t)
			person := enrichmenttest.Person(t, f, "alex@example.com")
			repo := enrichment.New(f.Store)
			p := enrichmenttest.Profile(t)
			_, err := repo.EnsurePersonEnrichmentProfile(ctx, p)
			require.NoError(t, err)
			consent := tc.name != "no consent"
			if consent {
				_, _, err = repo.GrantPersonEnrichmentConsent(ctx, p.Fingerprint, "test")
				require.NoError(t, err)
			}
			now := time.Now().UTC()
			if tc.name == "daily limit deferred" {
				store.SetPersonEnrichmentClockForTest(f.Store, func() time.Time { return now })
				_, err = f.Store.DB().ExecContext(ctx, f.Store.Rebind(`INSERT INTO person_enrichment_day_counters
					(profile_fingerprint, utc_day, requests_started) VALUES (?, ?, ?)`), p.Fingerprint, now.Format(time.DateOnly), p.MaxRequestsPerDay)
				require.NoError(t, err)
			}
			if tc.trigger != "" {
				due := now
				if tc.trigger != personenrichment.TriggerTracked {
					due = now.Truncate(24 * time.Hour).Add(24 * time.Hour)
				}
				require.NoError(t, repo.PutPersonEnrichmentWorkContext(ctx, enrichment.PersonEnrichmentWorkInput{
					PersonID: person.ID, ProfileFingerprint: p.Fingerprint, DueAt: due, Trigger: personenrichment.Trigger{Kind: tc.trigger, Generation: "test"},
				}))
			}
			if tc.name == "bound" {
				run, _, err := repo.StartRun(ctx, personenrichment.RunStart{Kind: "scheduled", RequestedBy: "test", RequestedAt: now})
				require.NoError(t, err)
				lease, err := repo.ClaimWork(ctx, personenrichment.ClaimOptions{RunID: run.ID, Owner: "test", ProviderName: p.Name, ProfileFingerprint: p.Fingerprint, Now: now, LeaseDuration: time.Minute})
				require.NoError(t, err)
				require.NotNil(t, lease)
			}
			got, err := ResearchProviders(ctx, repo, person.ID, []string{p.Fingerprint}, func(personenrichment.ProviderProfile) (string, bool, error) { return "", tc.name != "no key", nil })
			require.NoError(t, err)
			require.Len(t, got, 1)
			assert.Equal(t, p.Name, got[0].Name)
			assert.Equal(t, p.Fingerprint, got[0].Fingerprint)
			assert.Equal(t, consent, got[0].Consent)
			assert.Equal(t, tc.waiting, got[0].Waiting)
			if tc.notice == "" || tc.name == "no key" {
				assert.Equal(t, tc.notice, got[0].Notice)
			} else {
				assert.Contains(t, got[0].Notice, tc.notice)
			}
			if tc.name == "daily limit deferred" {
				now = now.Truncate(24 * time.Hour).Add(24 * time.Hour)
				got, err = ResearchProviders(ctx, repo, person.ID, []string{p.Fingerprint}, nil)
				require.NoError(t, err)
				require.Len(t, got, 1)
				assert.Empty(t, got[0].Notice)
			}
		})
	}
}
