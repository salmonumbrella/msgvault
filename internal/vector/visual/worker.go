package visual

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"go.kenn.io/docbank/document/voyage"
	"go.kenn.io/msgvault/internal/store"
)

type WorkerConfig struct {
	Dimension       int
	ProviderTimeout time.Duration
	LeaseDuration   time.Duration
	RenewInterval   time.Duration
	MaxBatchItems   int
	Now             func() time.Time
}

type WorkerResult struct {
	PageLimitReached bool
	Attempted        int64
	Succeeded        int64
	Failed           int64
	Skipped          int64

	ProviderRequests      int64
	ProviderInputs        int64
	ProviderInputsUnknown bool
	CacheHits             int64
	Published             int64
	Retryable             int64
	Terminal              int64
	Obsolete              int64
	CleanupFailures       int64
	Usage                 Usage
}

// Durable outcome kinds recorded with rejections. Terminal decisions are
// converged until their revision changes or an operator retries; retryable
// ones re-enter reconciliation on the next pass.
const (
	OutcomeTerminal  = "terminal"
	OutcomeRetryable = "retryable"
)

type Worker struct {
	archive  *store.Store
	provider Provider
	backend  Backend
	config   WorkerConfig
}

func NewWorker(
	archive *store.Store,
	provider Provider,
	backend Backend,
	config WorkerConfig,
) (*Worker, error) {
	if archive == nil || provider == nil || backend == nil {
		return nil, errors.New("visual worker requires archive, provider, and backend")
	}
	if config.Dimension <= 0 || config.ProviderTimeout <= 0 ||
		config.LeaseDuration <= config.ProviderTimeout {
		return nil, errors.New("visual worker requires a positive dimension and a provider timeout shorter than the lease")
	}
	if config.RenewInterval == 0 {
		config.RenewInterval = config.ProviderTimeout / 3
	}
	if config.RenewInterval <= 0 || config.RenewInterval >= config.LeaseDuration {
		return nil, errors.New("visual worker renewal interval must be shorter than its lease")
	}
	if config.MaxBatchItems == 0 {
		config.MaxBatchItems = voyage.MaxBatchItems
	}
	if config.MaxBatchItems < 1 {
		return nil, errors.New("visual worker batch size must be positive")
	}
	// Reusable inputs have independent leases and deadlines. Only the hosted
	// Voyage adapter can dispatch a probed document batch.
	if _, ok := provider.(preparingProvider); ok {
		p, ok := provider.(*VoyageProvider)
		if !ok || !slices.Contains(p.authorizedIDs, voyage.CapabilityBatchLimits) {
			config.MaxBatchItems = 1
		}
	}
	if config.Now == nil {
		config.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Worker{archive: archive, provider: provider, backend: backend, config: config}, nil
}

// Run publishes already-claimed reconciliation work. Every provider and vector
// operation happens outside archive transactions. Exact claim and source-fence
// checks remain in the archive prepare/commit operations.
func (w *Worker) Run(ctx context.Context, work []WorkItem) (result WorkerResult, runErr error) {
	defer result.finalizeOutcomes()
	if supervisorFromContext(ctx) == nil {
		var finish func() error
		ctx, finish = w.SupervisePass(ctx)
		defer func() { runErr = errors.Join(runErr, finish()) }()
	}
	supervisor := supervisorFromContext(ctx)
	for _, item := range work {
		supervisor.register(item.Claim)
	}
	for start := 0; start < len(work); start += w.config.MaxBatchItems {
		end := min(start+w.config.MaxBatchItems, len(work))
		if err := w.runBatch(ctx, work[start:end], &result); err != nil {
			return result, err
		}
	}
	return result, nil
}

// finalizeOutcomes projects durable attachment decisions, not provider calls
// or batch splits. Obsolete work is a skipped final decision and participates
// in the visual attempted invariant.
func (r *WorkerResult) finalizeOutcomes() {
	r.Succeeded = r.Published
	r.Failed = r.Retryable + r.Terminal
	r.Skipped = r.Obsolete
	r.Attempted = r.Succeeded + r.Failed + r.Skipped
}

func (w *Worker) runBatch(
	ctx context.Context,
	work []WorkItem,
	result *WorkerResult,
) (runErr error) {
	if len(work) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Every item retains the authority captured before its context/media reads.
	for _, item := range work {
		if item.policyContext != nil {
			if err := store.CheckConversationPolicyAdmission(store.WithConversationPolicyWorkFrom(ctx, item.policyContext)); err != nil {
				return err
			}
		}
	}
	ctx = store.WithConversationPolicyWorkFrom(ctx, work[0].policyContext)
	var captureErr error
	ctx, captureErr = w.archive.CaptureConversationPolicyWork(ctx)
	if captureErr != nil {
		return captureErr
	}
	// Reserve every publication before the provider request so source
	// changes during the request deterministically invalidate the pending
	// row; already-obsolete claims drop out here without a paid call.
	live := make([]WorkItem, 0, len(work))
	tokens := make([]string, 0, len(work))
	previousTokens := make([]string, 0, len(work))
	for index := range work {
		token, previousToken, ok, err := w.preparePublication(ctx, work[index], result)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		live = append(live, work[index])
		tokens = append(tokens, token)
		previousTokens = append(previousTokens, previousToken)
	}
	if len(live) == 0 {
		return nil
	}
	work = live
	documents := make([]DocumentInput, len(work))
	for index := range work {
		documents[index] = work[index].Document
	}
	policyCtx := ctx
	ctx = store.WithConversationPolicyVisualTokens(ctx, tokens)
	if err := store.CheckConversationPolicyAdmission(ctx); err != nil {
		return err
	}
	var embeddings []EmbeddingResult
	var prepared preparedDocuments
	var err error
	if provider, ok := w.provider.(preparingProvider); ok {
		prepareCtx, cancel := context.WithTimeout(ctx, w.config.ProviderTimeout)
		prepared, err = provider.prepareDocuments(prepareCtx, documents)
		if err == nil {
			err = prepareCtx.Err()
		}
		cancel()
		if err == nil && prepared == nil {
			return providerError(ErrProviderConfiguration, 0, errors.New("visual provider returned no prepared input"))
		}
	}
	ids := make([]inputIdentity, len(work))
	var shared *sharedInput
	if err == nil {
		if admissionErr := store.CheckConversationPolicyAdmission(ctx); admissionErr != nil {
			return admissionErr
		}
		for index := range work {
			ids[index], err = preparedIdentity(prepared, index, w.config.Dimension)
			if err != nil {
				return err
			}
		}
		id := ids[0]
		if id.model != "" {
			shared, err = w.acquireInput(ctx, work[0].Claim, id)
			if err != nil {
				if errors.Is(err, store.ErrVisualClaimLost) || errors.Is(err, store.ErrVisualSourceChanged) || errors.Is(err, store.ErrVisualOwnerMissing) {
					result.Obsolete++
					return nil
				}
				return err
			}
			switch shared.entry.State {
			case store.SharedVisualInputWaiting:
				// Acquire recorded a durable waiter and relinquished the claim.
				return nil
			case store.SharedVisualInputReady:
				return w.publish(ctx, work[0], tokens[0], previousTokens[0], shared.entry.Vector, result, id, shared)
			case store.SharedVisualInputProducer:
				defer func() {
					if shared.entry.ProducerToken != "" {
						runErr = errors.Join(runErr, w.abandonInput(ctx, shared))
					}
				}()
			default:
				return errors.New("unexpected shared visual input state")
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		embeddings, err = w.dispatch(ctx, documents, prepared, result)
	}
	if admissionErr := store.CheckConversationPolicyAdmission(policyCtx); admissionErr != nil {
		// The provider billed this completed request even though a policy
		// change now rejects its vectors.
		if err == nil {
			for _, embedding := range embeddings {
				mergeUsage(&result.Usage, embedding.Usage)
			}
		}
		return admissionErr
	}
	if err != nil {
		// Rejections bisect like oversized batches: a multi-item rejection
		// does not identify the offending document, and recording terminal
		// outcomes for the whole batch would permanently exclude valid
		// neighbors. Only a rejected SINGLETON is a durable decision.
		if (errors.Is(err, ErrProviderBatchTooLarge) || errors.Is(err, ErrProviderRejected)) && len(work) > 1 {
			middle := len(work) / 2
			if err := w.runBatch(policyCtx, work[:middle], result); err != nil {
				return err
			}
			return w.runBatch(policyCtx, work[middle:], result)
		}
		return w.recordProviderFailure(ctx, work, err, result)
	}
	ordered, usage, err := w.validateEmbeddings(work, embeddings)
	if err != nil {
		return w.recordProviderFailure(ctx, work, err, result)
	}
	mergeUsage(&result.Usage, usage)
	for index := range work {
		if err := w.publish(ctx, work[index], tokens[index], previousTokens[index], ordered[index], result, ids[index], shared); err != nil {
			return err
		}
	}
	return nil
}

func (w *Worker) validateEmbeddings(
	work []WorkItem,
	embeddings []EmbeddingResult,
) ([][]float32, Usage, error) {
	if len(embeddings) != len(work) {
		return nil, Usage{}, providerMalformedError(nil)
	}
	byOwner := make(map[Owner][]float32, len(embeddings))
	usage := Usage{}
	for _, embedding := range embeddings {
		if _, exists := byOwner[embedding.Owner]; exists ||
			len(embedding.Vector) != w.config.Dimension || !finiteVector(embedding.Vector) {
			return nil, Usage{}, providerMalformedError(nil)
		}
		byOwner[embedding.Owner] = embedding.Vector
		mergeUsage(&usage, embedding.Usage)
	}
	ordered := make([][]float32, len(work))
	for index, item := range work {
		vector, exists := byOwner[item.Document.Owner]
		if !exists {
			return nil, Usage{}, providerMalformedError(nil)
		}
		ordered[index] = vector
	}
	return ordered, usage, nil
}

func (w *Worker) recordProviderFailure(
	ctx context.Context,
	work []WorkItem,
	err error,
	result *WorkerResult,
) error {
	// A provider's per-request deadline is local to this owner. Record a
	// retryable outcome and continue the pass when the parent is still live.
	// Parent cancellation, by contrast, must end the pass and release claims.
	localDeadline := errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil
	if !localDeadline && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		releaseCtx := context.WithoutCancel(ctx)
		var releaseErr error
		for _, item := range work {
			releaseErr = errors.Join(releaseErr, releaseClaim(releaseCtx, w.archive, item.Claim))
		}
		if releaseErr != nil {
			return errors.Join(err, fmt.Errorf("release visual work: %w", releaseErr))
		}
		return err
	}
	// Authentication and configuration failures affect the complete run, not
	// one media owner. Keep claims retryable and surface the operator error.
	if !localDeadline && (errors.Is(err, ErrProviderUnauthorized) || errors.Is(err, ErrProviderConfiguration)) {
		for _, item := range work {
			_ = releaseClaim(ctx, w.archive, item.Claim)
		}
		return err
	}
	kind, reason := OutcomeRetryable, "provider_error"
	if localDeadline {
		reason = "provider_timeout"
	} else if errors.Is(err, ErrProviderBatchTooLarge) {
		kind, reason = OutcomeTerminal, string(ReasonProviderLimit)
	} else if errors.Is(err, ErrProviderRejected) {
		kind, reason = OutcomeTerminal, "provider_rejected"
	} else if errors.Is(err, ErrProviderMalformed) {
		reason = "provider_malformed_response"
	}
	for _, item := range work {
		if rejectErr := rejectClaim(ctx, w.archive, item.Claim, store.VisualOutcome{
			Kind: kind, Reason: reason,
		}); rejectErr != nil {
			if errors.Is(rejectErr, store.ErrVisualClaimLost) ||
				errors.Is(rejectErr, store.ErrVisualSourceChanged) ||
				errors.Is(rejectErr, store.ErrVisualOwnerMissing) {
				// The source moved underneath the failed request; the
				// reconciler re-evaluates it rather than recording an
				// outcome for content that no longer exists.
				result.Obsolete++
				continue
			}
			return rejectErr
		}
		if kind == OutcomeTerminal {
			result.Terminal++
		} else {
			result.Retryable++
		}
	}
	return nil
}

func finiteVector(vector []float32) bool {
	if len(vector) == 0 {
		return false
	}
	for _, value := range vector {
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return false
		}
	}
	return true
}

func mergeUsage(total *Usage, next Usage) {
	if !next.Available {
		return
	}
	total.Available = true
	total.TotalTokens += next.TotalTokens
}
