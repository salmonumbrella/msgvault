package peoplesweep

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
)

var (
	ErrNoteCaptureNotConfigured    = errors.New("no people provider is ready to read notes")
	ErrNoteCaptureSourceNotAllowed = errors.New("the selected people provider may not read notes")
	ErrNoteCapturePolicyRefused    = errors.New("the selected people provider can't read this note")
	ErrNoteCaptureEntryMismatch    = errors.New("person not linked to this note, or the note just changed")
	ErrNoteCaptureProviderFailed   = errors.New("note capture failed, check the provider and try again")
)

// NoteSnapshot separates the provider input from local review state.
type NoteSnapshot struct {
	Input                       NoteCaptureInput
	PersonID, EntryID, Revision int64
	People                      []int64
	Current                     map[string][]NoteCurrentValue
}

type NoteCurrentValue struct {
	ID   int64
	Text string
}

type NoteCaptureStore interface {
	ReadNoteSnapshot(ctx context.Context, personID, entryID int64) (NoteSnapshot, error)
	StartNoteCapture(ctx context.Context, runID string, snapshot NoteSnapshot) (int64, error)
	FinishNoteCapture(ctx context.Context, id int64, request ApplyRequest, proposals []NoteCaptureProposal, dropped int) error
	FailNoteCapture(ctx context.Context, id int64, class FailureClass) error
}

// CaptureNote runs one owner request without claiming the person's scheduled work.
func (w *Worker) CaptureNote(ctx context.Context, store NoteCaptureStore, personID, entryID int64) (id int64, err error) {
	profile, err := w.Config.Profile()
	if err != nil {
		return 0, ErrNoteCaptureNotConfigured
	}
	if !slices.Contains(profile.AllowedSources, SourceAuthoredNote) {
		return 0, ErrNoteCaptureSourceNotAllowed
	}
	if !profile.AllowSensitive {
		return 0, fmt.Errorf("%w: run msgvault person provider set <name> --allow-sensitive --yes, then review the consent text before running msgvault person provider consent <name> --yes and msgvault daemon restart", ErrNoteCapturePolicyRefused)
	}
	snapshot, err := store.ReadNoteSnapshot(ctx, personID, entryID)
	if err != nil {
		return 0, err
	}
	in := snapshot.Input
	if in.NoteDate < profile.SourceSince || (profile.SourceUntil != "" && in.NoteDate > profile.SourceUntil) {
		if profile.SourceUntil == "" {
			return 0, fmt.Errorf("%w: choose a note dated %s or later", ErrNoteCapturePolicyRefused, profile.SourceSince)
		}
		return 0, fmt.Errorf("%w: choose a note dated %s through %s", ErrNoteCapturePolicyRefused, profile.SourceSince, profile.SourceUntil)
	}
	req, err := NoteCaptureRequest(in, int64(w.Config.ExtractionMaxOutputTokens))
	if err != nil {
		return 0, err
	}
	prepared, err := w.Runner.PrepareStructured(ctx, req)
	if err != nil {
		slog.WarnContext(ctx, "could not prepare note capture", "error", err)
		return 0, errors.Join(ErrNoteCaptureNotConfigured, err)
	}
	execution, err := w.Runner.BeginStructuredExecution(ctx, prepared)
	if err != nil {
		slog.WarnContext(ctx, "could not start note capture", "error", err)
		return 0, errors.Join(ErrNoteCaptureNotConfigured, err)
	}
	send, err := execution.PrimaryCall(prepared)
	if err != nil {
		return 0, err
	}
	call := briefCall{runID: w.NewID(), attemptID: w.NewID(), profile: profile, resolvedAt: w.now(), lease: Lease{PersonID: personID}}
	_, err = w.Store.StartPersonSweepRun(ctx, StartRun{
		ID: call.runID, Kind: RunManual, Mode: RunIncremental, StartedAt: call.resolvedAt,
		ProgramFingerprint: NoteCaptureProgramFingerprint(), CatalogFingerprint: in.Catalog.Fingerprint,
		ProviderFingerprint: profile.Fingerprint,
	})
	if err != nil {
		return 0, err
	}
	defer func() {
		cleanup, cancel := personSweepCleanupContext(ctx)
		defer cancel()
		status := RunSucceeded
		if err != nil {
			status = RunFailed
		}
		err = errors.Join(err, w.Store.FinishPersonSweepRun(cleanup, call.runID, status, w.now()))
	}()
	envelope := []GenerationCursor{}
	hash, err := personSweepAttemptEnvelopeHash(envelope)
	if err != nil {
		return 0, err
	}
	err = w.Store.StartPersonSweepAttempt(ctx, StartAttempt{
		ID: call.attemptID, RunID: call.runID, PersonID: personID, Mode: RunIncremental,
		CursorEnvelope: envelope, EnvelopeHash: hash, StartedAt: call.resolvedAt,
	})
	if err != nil {
		return 0, err
	}
	var reservations []BudgetReservation
	accounting := sweepCallAccounting{budget: w.Config.Budgets}
	defer func() {
		if err == nil {
			return
		}
		class, _ := classifyPersonSweepFailure(err)
		err = w.finalizeFailure(ctx, call.lease, call.attemptID, reservations, accounting.completedUsage, err, call.resolvedAt)
		if id != 0 {
			cleanup, cancel := personSweepCleanupContext(ctx)
			defer cancel()
			err = errors.Join(err, store.FailNoteCapture(cleanup, id, class))
		}
	}()
	purpose := ProviderCallPurposeNoteCapture
	for ordinal := 0; ; ordinal++ {
		current, reserveErr := w.reserveStructuredCall(ctx, call, PacketBatch{Request: req}, prepared, 1, ordinal, purpose)
		if reserveErr != nil {
			return id, reserveErr
		}
		reservations = append(reservations, current.reservation)
		if ordinal == 0 {
			id, err = store.StartNoteCapture(ctx, call.runID, snapshot)
			if err != nil {
				return id, err
			}
		}
		start := w.now()
		response, sendErr := send.Execute(ctx, func(ctx context.Context) error {
			return w.Store.MarkPersonSweepBudgetStarted(ctx, current.reservation, call.lease)
		})
		if structuredResponseCompleted(response) {
			if recordErr := accounting.record(current, response, max(0, w.now().Sub(start))); recordErr != nil {
				return id, errors.Join(ErrNoteCaptureProviderFailed, recordErr)
			}
		}
		var failure *ValidationFailure
		if sendErr == nil {
			proposals, dropped, parseErr := ParseNoteCapture(response.Output, in)
			if parseErr == nil {
				return id, store.FinishNoteCapture(ctx, id, ApplyRequest{RunID: call.runID, AttemptID: call.attemptID, Lease: call.lease,
					Batches: accounting.completedBatches, Usage: accounting.totalUsage, Budget: accounting.budget, CompletedAt: w.now()}, proposals, dropped)
			}
			if ordinal != 0 {
				return id, errors.Join(ErrNoteCaptureProviderFailed, invalidOutputError{parseErr})
			}
			semantic, semanticErr := execution.SemanticValidationFailure(response)
			if semanticErr != nil {
				return id, errors.Join(ErrNoteCaptureProviderFailed, semanticErr)
			}
			failure = &semantic
		} else if ordinal != 0 || !errors.As(sendErr, &failure) || failure.repair {
			return id, errors.Join(ErrNoteCaptureProviderFailed, sendErr)
		}
		prepared, err = execution.PrepareRepair(*failure)
		if err != nil {
			return id, errors.Join(ErrNoteCaptureProviderFailed, err)
		}
		send, err = execution.RepairCall(prepared)
		if err != nil {
			return id, errors.Join(ErrNoteCaptureProviderFailed, err)
		}
		purpose = ProviderCallPurposeNoteCaptureRepair
	}
}
