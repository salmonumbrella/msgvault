package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"time"
)

type SharedVisualInputState string

const (
	SharedVisualInputProducer SharedVisualInputState = "producer"
	SharedVisualInputWaiting  SharedVisualInputState = "waiting"
	SharedVisualInputReady    SharedVisualInputState = "ready"
)

// SharedVisualInput is the result of a fenced lookup or producer acquisition.
type SharedVisualInput struct {
	State         SharedVisualInputState
	ProducerToken string
	LeaseExpires  time.Time
	Vector        []float32
}

// SharedVisualInputRequest identifies the exact provider-prepared input.
type SharedVisualInputRequest struct {
	Claim             VisualWorkClaim
	InputKey          string
	PolicyFingerprint string
	ModelIdentity     string
	LeaseDuration     time.Duration
}

func validateSharedVisualInputRequest(request SharedVisualInputRequest) error {
	if len(request.InputKey) != 64 || request.PolicyFingerprint == "" || request.ModelIdentity == "" ||
		request.LeaseDuration <= 0 {
		return errors.New("invalid shared visual input request")
	}
	if _, err := hex.DecodeString(request.InputKey); err != nil {
		return errors.New("invalid shared visual input key")
	}
	return validateVisualOwner(request.Claim.Owner)
}

// ErrSharedVisualProducerLost means a producer lease expired or was replaced.
var ErrSharedVisualProducerLost = errors.New("shared visual input producer lease lost")

// RenewSharedVisualProducer extends a still-live producer lease while the
// producer's owner remains eligible and its owner claim is held.
func (s *Store) RenewSharedVisualProducer(ctx context.Context, request SharedVisualInputRequest, token string) error {
	if err := validateSharedVisualInputRequest(request); err != nil {
		return err
	}
	if token == "" {
		return ErrSharedVisualProducerLost
	}
	return retryBusyWriteErr(ctx, s, "renew shared visual producer", func() error {
		return s.withSharedVisualOwner(ctx, request, func(q querier, _ int) error {
			now := time.Now().UTC()
			result, err := q.Exec(`UPDATE visual_shared_inputs SET lease_expires_at=?
				WHERE generation_id=? AND input_key=? AND producer_token=? AND vector_bytes IS NULL AND lease_expires_at>?`,
				now.Add(request.LeaseDuration), request.Claim.GenerationID, request.InputKey, token, now)
			if err != nil {
				return err
			}
			count, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if count != 1 {
				return ErrSharedVisualProducerLost
			}
			return nil
		})
	})
}

// ReleaseSharedVisualProducer makes a failed attempt immediately reclaimable.
// The token fences this best-effort release even after the owner claim is gone.
func (s *Store) ReleaseSharedVisualProducer(ctx context.Context, request SharedVisualInputRequest, token string) error {
	if err := validateSharedVisualInputRequest(request); err != nil {
		return err
	}
	if token == "" {
		return ErrSharedVisualProducerLost
	}
	return retryBusyWriteErr(ctx, s, "release shared visual producer", func() error {
		return s.withSourceMaintenanceGateContext(ctx, func(tx *loggedTx) error {
			q := boundQuerier{ctx: ctx, q: tx}
			now := time.Now().UTC()
			res, err := q.Exec(`UPDATE visual_shared_inputs SET lease_expires_at=?
				WHERE generation_id=? AND input_key=? AND producer_token=? AND vector_bytes IS NULL`,
				now, request.Claim.GenerationID, request.InputKey, token)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrSharedVisualProducerLost
			}
			return wakeVisualWaiters(q, request, now)
		})
	})
}

func wakeVisualWaiters(q querier, request SharedVisualInputRequest, now time.Time) error {
	_, err := q.Exec(`UPDATE visual_work_waiters SET next_attempt_at=? WHERE generation_id=? AND input_key=?`,
		now, request.Claim.GenerationID, request.InputKey)
	return err
}

// CommitSharedVisualPublication admits the first successful vector and the
// owner's native publication together. A hit must still match the pinned
// reference and exact bytes acquired before writing to the backend.
func (s *Store) CommitSharedVisualPublication(ctx context.Context, request SharedVisualInputRequest, token string, vector []float32, publicationToken string) error {
	if err := validateSharedVisualInputRequest(request); err != nil {
		return err
	}
	if publicationToken == "" {
		return errors.New("visual vector token is required")
	}
	return retryBusyWriteErr(ctx, s, "commit shared visual publication", func() error {
		return s.withSharedVisualOwner(ctx, request, func(q querier, dimension int) error {
			encoded, err := encodeSharedVisualVector(vector, dimension)
			if err != nil {
				return err
			}
			if token == "" {
				claim := request.Claim
				var stored []byte
				err = q.QueryRow(`SELECT i.vector_bytes FROM visual_shared_inputs i
					JOIN visual_shared_input_refs r ON r.generation_id=i.generation_id AND r.input_key=i.input_key
					WHERE i.generation_id=? AND i.input_key=? AND i.policy_fingerprint=? AND i.model_identity=?
					AND i.dimension=? AND r.message_id=? AND r.blob_hash=? AND r.media_input_key=?
					AND r.revision=? AND r.source_fence=? AND r.claimed_content_stamp=?`,
					claim.GenerationID, request.InputKey, request.PolicyFingerprint, request.ModelIdentity, dimension,
					claim.Owner.MessageID, claim.Owner.BlobHash, claim.Owner.MediaInputKey,
					claim.ProposedRevision, claim.SourceFence, claim.ContentStamp).Scan(&stored)
				if errors.Is(err, sql.ErrNoRows) || (err == nil && !bytes.Equal(stored, encoded)) {
					return ErrSharedVisualProducerLost
				}
				if err != nil {
					return err
				}
				return s.publishVisualToken(q, claim, publicationToken, request.InputKey)
			}
			now := time.Now().UTC()
			claim := request.Claim
			result, err := q.Exec(`UPDATE visual_shared_inputs SET vector_bytes=?
				WHERE generation_id=? AND input_key=? AND policy_fingerprint=? AND model_identity=?
				AND dimension=? AND producer_token=? AND vector_bytes IS NULL AND lease_expires_at>?
				AND EXISTS (SELECT 1 FROM visual_shared_input_refs r WHERE r.generation_id=?
				AND r.message_id=? AND r.blob_hash=? AND r.media_input_key=? AND r.input_key=?
				AND r.revision=? AND r.source_fence=? AND r.claimed_content_stamp=?)`,
				encoded, claim.GenerationID, request.InputKey, request.PolicyFingerprint, request.ModelIdentity,
				dimension, token, now, claim.GenerationID, claim.Owner.MessageID, claim.Owner.BlobHash,
				claim.Owner.MediaInputKey, request.InputKey, claim.ProposedRevision, claim.SourceFence, claim.ContentStamp)
			if err != nil {
				return err
			}
			count, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if count != 1 {
				return ErrSharedVisualProducerLost
			}
			if err := wakeVisualWaiters(q, request, now); err != nil {
				return err
			}
			return s.publishVisualToken(q, claim, publicationToken, request.InputKey)
		})
	})
}

// withSharedVisualOwner serializes short ledger transactions per generation.
// The generation lock precedes owner claim/waiter and shared-input locks on
// PostgreSQL; no transaction is held while preparing or embedding media.
func (s *Store) withSharedVisualOwner(ctx context.Context, request SharedVisualInputRequest, fn func(querier, int) error) error {
	return s.withConversationPolicySourceMaintenanceGate(ctx, func(tx *loggedTx) error {
		q := boundQuerier{ctx: ctx, q: tx}
		query := `SELECT state,dimension,COALESCE(consent_policy_fingerprint,'') FROM visual_generations WHERE id=? AND consented_at IS NOT NULL`
		if s.IsPostgreSQL() {
			query += ` FOR UPDATE`
		}
		var state VisualGenerationState
		var dimension int
		var policy string
		if err := q.QueryRow(query, request.Claim.GenerationID).Scan(&state, &dimension, &policy); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrVisualClaimLost
			}
			return err
		}
		if state == VisualGenerationRetired || policy != request.PolicyFingerprint {
			return ErrVisualClaimLost
		}
		if err := s.verifyVisualClaim(q, request.Claim, time.Now().UTC()); err != nil {
			return err
		}
		if err := verifyVisualOwner(q, request.Claim.Owner); err != nil {
			return err
		}
		if err := s.CheckConversationPolicyMessagesTx(ctx, tx.Tx, []int64{request.Claim.Owner.MessageID}); err != nil {
			return err
		}
		changed, err := visualOwnerChangedAfter(q, request.Claim.Owner, request.Claim.SourceFence)
		if err != nil {
			return err
		}
		if !changed {
			changed, err = visualOwnerContextChanged(q, request.Claim)
			if err != nil {
				return err
			}
		}
		if changed {
			return ErrVisualSourceChanged
		}
		return fn(q, dimension)
	})
}

// AcquireSharedVisualInput registers this owner and either returns a durable
// ready vector, grants a uniquely fenced producer lease, or durably schedules
// the owner to retry after the current producer lease expires.
func (s *Store) AcquireSharedVisualInput(ctx context.Context, request SharedVisualInputRequest) (SharedVisualInput, error) {
	if err := validateSharedVisualInputRequest(request); err != nil {
		return SharedVisualInput{}, err
	}
	token, err := newVisualVectorToken()
	if err != nil {
		return SharedVisualInput{}, err
	}
	var result SharedVisualInput
	err = retryBusyWriteErr(ctx, s, "acquire shared visual input", func() error {
		result = SharedVisualInput{}
		return s.withSharedVisualOwner(ctx, request, func(q querier, dimension int) error {
			now := time.Now().UTC()
			var policy, identity, producer string
			var storedDimension int
			var expires time.Time
			var encoded []byte
			query := `SELECT policy_fingerprint,model_identity,dimension,producer_token,lease_expires_at,vector_bytes
				FROM visual_shared_inputs WHERE generation_id=? AND input_key=?`
			if s.IsPostgreSQL() {
				query += " FOR UPDATE"
			}
			err := q.QueryRow(query, request.Claim.GenerationID, request.InputKey).
				Scan(&policy, &identity, &storedDimension, &producer, &expires, &encoded)
			if errors.Is(err, sql.ErrNoRows) {
				expires = now.Add(request.LeaseDuration)
				if _, err := q.Exec(`INSERT INTO visual_shared_inputs(generation_id,input_key,policy_fingerprint,model_identity,dimension,producer_token,lease_expires_at)
					VALUES(?,?,?,?,?,?,?)`, request.Claim.GenerationID, request.InputKey, request.PolicyFingerprint,
					request.ModelIdentity, dimension, token, expires); err != nil {
					return err
				}
				result.State, result.ProducerToken, result.LeaseExpires = SharedVisualInputProducer, token, expires
			} else if err != nil {
				return err
			} else {
				if policy != request.PolicyFingerprint || identity != request.ModelIdentity || storedDimension != dimension {
					return errors.New("shared visual input identity mismatch")
				}
				switch {
				case encoded != nil:
					result.Vector, err = decodeSharedVisualVector(encoded, dimension)
					if err != nil {
						return err
					}
					result.State = SharedVisualInputReady
				case !expires.After(now):
					expires = now.Add(request.LeaseDuration)
					if _, err := q.Exec(`UPDATE visual_shared_inputs SET producer_token=?,lease_expires_at=? WHERE generation_id=? AND input_key=?`,
						token, expires, request.Claim.GenerationID, request.InputKey); err != nil {
						return err
					}
					result.State, result.ProducerToken, result.LeaseExpires = SharedVisualInputProducer, token, expires
				default:
					result.State, result.LeaseExpires = SharedVisualInputWaiting, expires
				}
			}
			if err := attachSharedVisualReference(q, request); err != nil {
				return err
			}
			if result.State == SharedVisualInputWaiting {
				if _, err := q.Exec(`UPDATE visual_work_waiters SET input_key=?,next_attempt_at=?
					WHERE generation_id=? AND message_id=? AND blob_hash=? AND media_input_key=? AND waiter_token=?`,
					request.InputKey, expires, request.Claim.GenerationID, request.Claim.Owner.MessageID,
					request.Claim.Owner.BlobHash, request.Claim.Owner.MediaInputKey, request.Claim.WaiterToken); err != nil {
					return err
				}
				return releaseVisualClaim(q, s.dialect, request.Claim)
			}
			return nil
		})
	})
	return result, err
}

func attachSharedVisualReference(q querier, request SharedVisualInputRequest) error {
	claim := request.Claim
	var previous string
	err := q.QueryRow(`SELECT input_key FROM visual_shared_input_refs WHERE generation_id=? AND message_id=? AND blob_hash=? AND media_input_key=?`,
		claim.GenerationID, claim.Owner.MessageID, claim.Owner.BlobHash, claim.Owner.MediaInputKey).Scan(&previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	if _, err := q.Exec(`INSERT INTO visual_shared_input_refs(generation_id,message_id,blob_hash,media_input_key,input_key,revision,source_fence,claimed_content_stamp)
		VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(generation_id,message_id,blob_hash,media_input_key) DO UPDATE SET
		input_key=excluded.input_key,revision=excluded.revision,source_fence=excluded.source_fence,claimed_content_stamp=excluded.claimed_content_stamp`,
		claim.GenerationID, claim.Owner.MessageID, claim.Owner.BlobHash, claim.Owner.MediaInputKey,
		request.InputKey, claim.ProposedRevision, claim.SourceFence, claim.ContentStamp); err != nil {
		return err
	}
	if previous != "" && previous != request.InputKey {
		_, err = q.Exec(`DELETE FROM visual_shared_inputs WHERE generation_id=? AND input_key=? AND NOT EXISTS
			(SELECT 1 FROM visual_shared_input_refs WHERE generation_id=? AND input_key=?)`,
			claim.GenerationID, previous, claim.GenerationID, previous)
	}
	return err
}

func encodeSharedVisualVector(vector []float32, dimension int) ([]byte, error) {
	if len(vector) != dimension || dimension <= 0 {
		return nil, errors.New("invalid shared visual vector dimension")
	}
	encoded := make([]byte, dimension*4)
	for index, value := range vector {
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return nil, errors.New("non-finite shared visual vector")
		}
		binary.LittleEndian.PutUint32(encoded[index*4:], math.Float32bits(value))
	}
	return encoded, nil
}

func decodeSharedVisualVector(encoded []byte, dimension int) ([]float32, error) {
	if dimension <= 0 || len(encoded) != dimension*4 {
		return nil, errors.New("invalid stored shared visual vector")
	}
	vector := make([]float32, dimension)
	for index := range vector {
		vector[index] = math.Float32frombits(binary.LittleEndian.Uint32(encoded[index*4:]))
		if math.IsNaN(float64(vector[index])) || math.IsInf(float64(vector[index]), 0) {
			return nil, errors.New("non-finite stored shared visual vector")
		}
	}
	return vector, nil
}

func dropVisualReference(q querier, generationID int64, owner VisualOwner) error {
	_, err := q.Exec(`DELETE FROM visual_shared_input_refs WHERE generation_id=? AND message_id=? AND blob_hash=? AND media_input_key=?`,
		generationID, owner.MessageID, owner.BlobHash, owner.MediaInputKey)
	return err
}
