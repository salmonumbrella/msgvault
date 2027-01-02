package peoplesweep

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type captureFixture struct {
	input    NoteCaptureInput
	started  bool
	finished bool
}

func (f *captureFixture) ReadNoteSnapshot(context.Context, int64, int64) (NoteSnapshot, error) {
	return NoteSnapshot{Input: f.input}, nil
}
func (f *captureFixture) StartNoteCapture(context.Context, string, NoteSnapshot) (int64, error) {
	f.started = true
	return 1, nil
}
func (f *captureFixture) FinishNoteCapture(context.Context, int64, ApplyRequest, []NoteCaptureProposal, int) error {
	f.finished = true
	return nil
}
func (f *captureFixture) FailNoteCapture(context.Context, int64, FailureClass) error { return nil }

type captureAuthority struct {
	workerRepairAuthority

	driver      *workerRepairDriver
	fingerprint string
	until       int
	unchecked   bool
}

func (a captureAuthority) HasSuccessfulPersonInferenceCheck(context.Context, string) (bool, error) {
	return !a.unchecked, nil
}

func (a captureAuthority) HasActivePersonInferenceConsent(_ context.Context, fingerprint string) (bool, error) {
	return fingerprint == a.fingerprint && a.driver.calls < a.until, nil
}

func TestNoteCaptureProviderGates(t *testing.T) {
	for _, test := range []struct {
		name  string
		want  error
		calls int
	}{
		{"source", ErrNoteCaptureSourceNotAllowed, 0}, {"sensitive", ErrNoteCapturePolicyRefused, 0}, {"range", ErrNoteCapturePolicyRefused, 0},
		{"unchecked", ErrNoteCaptureNotConfigured, 0}, {"old consent", ErrPersonSweepConsentRevoked, 0}, {"budget", ErrBudgetExceeded, 0},
		{"withdrawn", ErrSharedOfferUnavailable, 0}, {"changed", ErrSharedOfferUnavailable, 0},
		{"withdrawn repair", ErrSharedOfferUnavailable, 1}, {"changed repair", ErrSharedOfferUnavailable, 1}, {"revoked repair", ErrPersonSweepConsentRevoked, 1},
		{"invalid repair", ErrNoteCaptureProviderFailed, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg, _ := workerTestConfig(t)
			offer := &SharedProvider{Label: "App", Endpoint: "http://127.0.0.1:8080/v1", Model: "example"}
			mutateTestProvider(&cfg, func(p *ProviderConfig) {
				supplier := offer.ProviderConfig()
				p.PresetID, p.SupplierLabel, p.Endpoint, p.Model = supplier.PresetID, supplier.SupplierLabel, supplier.Endpoint, supplier.Model
				p.Auth, p.Credential, p.CredentialEnv = supplier.Auth, supplier.Credential, ""
				p.AllowSensitive = test.name != "sensitive"
				if test.name == "range" {
					p.SourceUntil = "2025-12-31"
				}
			})
			old, err := cfg.Profile()
			require.NoError(t, err)
			if test.name != "source" {
				mutateTestProvider(&cfg, func(p *ProviderConfig) { p.AllowedSources = append(p.AllowedSources, SourceAuthoredNote) })
			}
			profile, err := cfg.Profile()
			require.NoError(t, err)
			bad := briefDriverResponse(json.RawMessage(`{"wrong":true}`), "bad")
			driver := &workerRepairDriver{responses: []DriverResponse{bad, bad}}
			auth := captureAuthority{driver: driver, fingerprint: profile.Fingerprint, until: 3, unchecked: test.name == "unchecked"}
			if test.name == "old consent" {
				auth.fingerprint = old.Fingerprint
			}
			if test.name == "revoked repair" {
				auth.until = 1
			}
			runner, err := NewRunner(cfg, auth, NewTestDriverRegistry(ProtocolOpenAIChat, driver), NewCredentialResolver(nil, nil), WithSharedOffer(func() (*SharedProvider, error) {
				if driver.calls >= test.calls {
					switch test.name {
					case "withdrawn", "withdrawn repair":
						return nil, ErrSharedOfferUnavailable
					case "changed", "changed repair":
						changed := *offer
						changed.Label = "Other"
						return &changed, nil
					}
				}
				return offer, nil
			}))
			require.NoError(t, err)
			work := &workerFailureStore{}
			if test.name == "budget" {
				work.reserveErrAt = 1
			}
			worker := Worker{Config: cfg, Store: work, Runner: runner, Clock: time.Now, NewID: func() string { return "test" }}
			fixture := &captureFixture{input: noteCaptureFixture()}
			_, err = worker.CaptureNote(t.Context(), fixture, 7, 42)
			require.ErrorIs(t, err, test.want)
			if test.name == "sensitive" {
				require.ErrorContains(t, err, "consent <name> --yes")
			}
			assert.Equal(t, test.calls, driver.calls)
			switch test.name {
			case "source", "sensitive", "range", "unchecked", "old consent", "withdrawn", "changed":
				assert.Empty(t, work.started)
				assert.Empty(t, work.finished)
			}
			assert.Equal(t, test.calls > 0, fixture.started)
			assert.False(t, fixture.finished)
		})
	}
}

func TestAuthoredNoteSweepLanes(t *testing.T) {
	only := runBriefWorkerCase(t, briefWorkerCase{provider: func(p *ProviderConfig) { p.AllowedSources = []SourceClass{SourceAuthoredNote} }, runRequest: &RunRequest{Kind: RunScheduled, Mode: RunIncremental}})
	require.NoError(t, only.err)
	assert.Empty(t, only.store.gaps)
	assert.Empty(t, only.store.finished)
	mixed := runBriefWorkerCase(t, briefWorkerCase{provider: func(p *ProviderConfig) { p.AllowedSources = append(p.AllowedSources, SourceAuthoredNote) }, mode: BriefModeSkip,
		responses: []DriverResponse{briefDriverResponse(json.RawMessage(`{"claims":[]}`), "extract")}})
	require.NoError(t, mixed.err)
	require.Len(t, mixed.store.started, 1)
	for _, cursor := range mixed.store.started[0].CursorEnvelope {
		assert.Equal(t, SourceConversationText, cursor.Key.SourceLane)
	}
}
