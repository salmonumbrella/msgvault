package visual

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"hash"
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
	key       string
	policy    string
	model     string
	mediaOnly bool
}

// Each adapter hashes exactly the ordered parts it will send for one owner.
// A provider can report coverage without opting into reuse.
type keyedDocuments interface {
	preparedDocuments
	writeInput(d *inputDigest, index int) (policy string, err error)
}

// verifiedDocuments is reserved for adapters that verify the deployment's
// immutable revision before lookup and enforce it on every inference response.
// A configured model name or a generation fingerprint cannot supply this.
type verifiedDocuments interface {
	keyedDocuments
	verifiedModelRevision() string
}

func (*preparedBuiltinDocuments) verifiedModelRevision() string { return vector.BuiltinVisualModel }

type inputDigest struct{ hash.Hash }

func (d *inputDigest) field(value string) { writeRevisionField(d, value) }
func (d *inputDigest) media(data []byte) {
	d.field(strconv.Itoa(len(data)))
	_, _ = d.Write(data)
}
func (d *inputDigest) kit(inputs []embedclient.Input, index int) error {
	if index < 0 || index >= len(inputs) {
		return providerMalformedError(nil)
	}
	input := inputs[index]
	d.field(string(input.Role))
	d.field(input.Text)
	d.field(input.MediaType)
	d.media(input.Data)
	return nil
}

func (p *preparedBuiltinDocuments) writeInput(d *inputDigest, index int) (string, error) {
	d.field("builtin-jpeg-v1:768:normalization-none:pad256")
	return p.owner.PolicyFingerprint(), d.kit(p.inputs, index)
}
func (p *preparedKitDocuments) writeInput(d *inputDigest, index int) (string, error) {
	d.field("kit-media-v1")
	return p.provider.PolicyFingerprint(), d.kit(p.inputs, index)
}
func (p *preparedVoyageDocuments) writeInput(d *inputDigest, index int) (string, error) {
	if index < 0 || index >= len(p.inputs) {
		return "", providerMalformedError(nil)
	}
	d.field("voyage-document-v1")
	for _, part := range p.inputs[index].Parts {
		if part.Media == nil {
			d.field("text")
			d.field(part.Text)
			continue
		}
		d.field("media")
		metadata, err := json.Marshal(part.Media.Metadata, json.Deterministic(true))
		if err != nil {
			return "", err
		}
		d.field(string(metadata))
		d.media(part.Media.Bytes)
	}
	return p.provider.PolicyFingerprint(), nil
}

func preparedIdentity(prepared preparedDocuments, index, dimension int) (inputIdentity, error) {
	inputs, ok := prepared.(keyedDocuments)
	if !ok {
		return inputIdentity{}, nil
	}
	d := &inputDigest{sha256.New()}
	d.field("visual-input-v1")
	d.field(strconv.Itoa(dimension))
	policy, err := inputs.writeInput(d, index)
	if err != nil {
		return inputIdentity{}, err
	}
	var revision string
	if verified, ok := inputs.(verifiedDocuments); ok {
		revision = verified.verifiedModelRevision()
	}
	d.field(policy)
	d.field(revision)
	_, mediaOnly := prepared.(*preparedBuiltinDocuments)
	return inputIdentity{key: hex.EncodeToString(d.Sum(nil)), policy: policy, model: revision, mediaOnly: mediaOnly}, nil
}

// Voyage retries the entire encoded batch. Kit sends singletons. Every worker
// split starts a new dispatch, so each transport attempt has a fixed width.
type attemptCounterKey struct{}

func (w *Worker) dispatch(ctx context.Context, documents []DocumentInput, prepared preparedDocuments, result *WorkerResult) ([]EmbeddingResult, error) {
	ctx, cancel := context.WithTimeout(ctx, w.config.ProviderTimeout)
	defer cancel()
	if _, ok := prepared.(keyedDocuments); ok {
		var attempts atomic.Int64
		ctx = context.WithValue(ctx, attemptCounterKey{}, &attempts)
		defer func() {
			result.ProviderRequests += attempts.Load()
			result.ProviderInputs += attempts.Load() * int64(len(documents))
		}()
	} else {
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
		Claim: claim, InputKey: id.key, ModelIdentity: id.model, MediaOnly: id.mediaOnly, PolicyFingerprint: id.policy, LeaseDuration: w.config.LeaseDuration,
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
