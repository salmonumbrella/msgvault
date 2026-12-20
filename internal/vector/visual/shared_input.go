package visual

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"sync/atomic"

	"go.kenn.io/kit/embedclient"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/vector"
)

// inputIdentity describes a single prepared document. Hosted providers expose
// mutable aliases, so their keys are for coverage only. A builtin key is usable
// for inference reuse because discovery and every response verify the pin.
type inputIdentity struct {
	key    string
	policy string
	model  string
}

func preparedIdentity(prepared preparedDocuments, dimension int) (inputIdentity, error) {
	h := sha256.New()
	field := func(value string) { writeRevisionField(h, value) }
	media := func(data []byte) {
		field(strconv.Itoa(len(data)))
		_, _ = h.Write(data)
	}
	kit := func(input embedclient.Input) {
		field(string(input.Role))
		field(input.Text)
		field(input.MediaType)
		media(input.Data)
	}
	field("visual-input-v1")
	field(strconv.Itoa(dimension))
	var id inputIdentity
	switch p := prepared.(type) {
	case *preparedBuiltinDocuments:
		field("builtin-jpeg-v1:768:normalization-none:pad256")
		id.model = vector.BuiltinVisualModel
		id.policy = p.owner.PolicyFingerprint()
		kit(p.inputs[0])
	case *preparedKitDocuments:
		field("kit-media-v1")
		id.policy = p.provider.PolicyFingerprint()
		kit(p.inputs[0])
	case *preparedVoyageDocuments:
		field("voyage-document-v1")
		id.policy = p.provider.PolicyFingerprint()
		for _, part := range p.inputs[0].Parts {
			if part.Media == nil {
				field("text")
				field(part.Text)
				continue
			}
			field("media")
			metadata, err := json.Marshal(part.Media.Metadata)
			if err != nil {
				return inputIdentity{}, err
			}
			field(string(metadata))
			media(part.Media.Bytes)
		}
	default:
		return inputIdentity{}, nil
	}
	field(id.policy)
	field(id.model)
	id.key = hex.EncodeToString(h.Sum(nil))
	return id, nil
}

// Each production dispatch contains one prepared document. Count at the
// policy transport, below provider retries, excluding queries and discovery.
type attemptCounterKey struct{}

func (w *Worker) dispatch(ctx context.Context, documents []DocumentInput, prepared preparedDocuments, result *WorkerResult) ([]EmbeddingResult, error) {
	ctx, cancel := context.WithTimeout(ctx, w.config.ProviderTimeout)
	defer cancel()
	switch prepared.(type) {
	case *preparedKitDocuments, *preparedVoyageDocuments, *preparedBuiltinDocuments:
		var attempts atomic.Int64
		ctx = context.WithValue(ctx, attemptCounterKey{}, &attempts)
		defer func() {
			result.ProviderRequests += attempts.Load()
			result.ProviderInputs += attempts.Load()
		}()
	default:
		result.ProviderInputsUnknown = true
		result.ProviderRequests++
	}
	var embeddings []EmbeddingResult
	var err error
	if prepared != nil {
		embeddings, err = prepared.embed(ctx)
	} else {
		embeddings, err = w.provider.EmbedDocuments(ctx, documents)
	}
	if err == nil {
		err = ctx.Err()
	}
	return embeddings, err
}

type sharedInput struct {
	request store.SharedVisualInputRequest
	entry   store.SharedVisualInput
}

func (w *Worker) acquireInput(ctx context.Context, claim store.VisualWorkClaim, id inputIdentity) (*sharedInput, error) {
	shared := &sharedInput{request: store.SharedVisualInputRequest{
		Claim: claim, InputKey: id.key, ModelIdentity: id.model, PolicyFingerprint: id.policy, LeaseDuration: w.config.LeaseDuration,
	}}
	err := mutateSupervisedClaim(ctx, claim, func(item *supervisedClaim) (bool, error) {
		entry, err := w.archive.AcquireSharedVisualInput(ctx, shared.request)
		if err != nil {
			return false, err
		}
		shared.entry = entry
		if entry.State == store.SharedVisualInputProducer {
			item.producer = shared
		}
		return entry.State == store.SharedVisualInputWaiting, nil
	})
	return shared, err
}

// On failed inference or publication, make followers due without waiting for
// the lease. The incarnation check prevents cleanup from releasing a successor.
func (w *Worker) abandonInput(ctx context.Context, shared *sharedInput) error {
	// Producer cleanup must also run on cancellation.
	ctx = context.WithoutCancel(ctx)
	err := mutateSupervisedClaim(ctx, shared.request.Claim, func(item *supervisedClaim) (bool, error) {
		item.producer = nil
		return false, w.archive.ReleaseSharedVisualProducer(ctx, shared.request, shared.entry.ProducerToken)
	})
	if errors.Is(err, store.ErrSharedVisualProducerLost) {
		return nil
	}
	return err
}
