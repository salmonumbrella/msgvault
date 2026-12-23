package mcpevents

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"go.kenn.io/kit/atomicfile"
	"go.kenn.io/msgvault/internal/fileutil"
	"go.kenn.io/msgvault/internal/store"
)

const (
	defaultMaxSubscriptions = 64
	scanBatchSize           = 2000
	maxScanPagesPerPass     = 16
	maxMessageAge           = 72 * time.Hour
	secretRotationGrace     = 60 * time.Second
	initialBackoff          = 30 * time.Second
	maxBackoff              = time.Hour
	maxConcurrentDeliveries = 4
	stateFileVersion        = 1
	maxStateFileBytes       = 1 << 20
	DefaultPollInterval     = 15 * time.Second
)

// Store is the read-only archive dependency for MCP Events.
type Store interface {
	GetPersonContext(context.Context, int64) (*store.Person, error)
	ResolveRetiredPersonUIDContext(context.Context, string) (*store.PersonUIDAlias, error)
	GetSourceByIDContext(context.Context, int64) (*store.Source, error)
	ListChangedMessages(ctx context.Context, cursor store.ChangedMessagesCursor, limit int) (store.ChangedMessagePage, error)
	ConversationExistsContext(ctx context.Context, conversationID int64) (bool, error)
}

// IdleHold prevents daemon idle shutdown while active subscriptions exist
// without counting background scans as external activity or blocking archive mutations.
type IdleHold interface {
	BeginMaintenanceWorkContext(ctx context.Context) (func(), bool)
}

// ServiceOptions configures a Service.
type ServiceOptions struct {
	StatePath string
	Store     Store
	IdleHold  IdleHold
	Logger    *slog.Logger
	Now       func() time.Time
	// Optional network hooks (production uses defaults; tests replace them).
	LookupNetIP func(ctx context.Context, host string) ([]netip.Addr, error)
	DialContext func(ctx context.Context, network, address string) (net.Conn, error)
	TLSConfig   *tls.Config
}

type stateFile struct {
	Version       int                     `json:"version"`
	Subscriptions []persistedSubscription `json:"subscriptions"`
}

type persistedSubscription struct {
	ID              string    `json:"id"`
	ConversationID  int64     `json:"conversation_id,omitzero"`
	PersonID        int64     `json:"person_id,omitzero"`
	PersonUID       string    `json:"person_uid,omitzero"`
	SourceCreatedAt time.Time `json:"source_created_at,omitzero"`
	SourceID        int64     `json:"source_id,omitzero"`
	IncomingOnly    bool      `json:"incoming_only"`
	URL             string    `json:"url"`
	Secret          []byte    `json:"secret"`
	ExpiresAt       time.Time `json:"expires_at"`
}

type pendingPing struct {
	WebhookID string
	EventID   string
	Timestamp time.Time
}

type subscription struct {
	persistedSubscription

	// In-memory delivery, scan-start, and rotation state (never persisted).
	participants  []int64
	startAt       time.Time
	prevSecret    []byte
	prevUntil     time.Time
	pending       *pendingPing
	dirty         bool
	failures      int
	nextAttemptAt time.Time
}

type deliveryTask struct {
	sub  *subscription
	ping pendingPing
}

// Service owns opt-in native MCP Events subscriptions and background ping delivery.
type Service struct {
	statePath     string
	store         Store
	idleHold      IdleHold
	client        *webhookClient
	verifyLimiter *rate.Limiter
	maxSubs       int
	scanBatch     int
	maxScanPages  int
	replaceFile   func(path string, data []byte, perm os.FileMode) error
	now           func() time.Time
	logger        *slog.Logger

	mu              sync.Mutex
	subs            map[string]*subscription
	scanCursor      store.ChangedMessagesCursor
	scanInitialized bool
	scanEpoch       uint64
	releaseIdle     func()
}

// NewService constructs a Service and loads any active persisted subscriptions.
// Each restored subscription receives one startup ping to cover changes missed
// while the daemon was offline.
func NewService(opts ServiceOptions) (*Service, error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	s := &Service{
		statePath:     opts.StatePath,
		store:         opts.Store,
		idleHold:      opts.IdleHold,
		verifyLimiter: rate.NewLimiter(rate.Every(6*time.Second), 10),
		maxSubs:       defaultMaxSubscriptions,
		scanBatch:     scanBatchSize,
		maxScanPages:  maxScanPagesPerPass,
		replaceFile:   fileutil.SecureReplaceFile,
		now:           opts.Now,
		logger:        logger,
		subs:          make(map[string]*subscription),
	}
	s.client = newWebhookClient(opts, s.currentTime)
	if s.statePath != "" {
		if err := s.loadState(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Enabled reports whether opt-in MCP Events are enabled.
func (s *Service) Enabled() bool { return s != nil }

// SyncIdleHold ensures the daemon idle hold matches whether active subscriptions exist.
func (s *Service) SyncIdleHold(ctx context.Context) {
	if !s.Enabled() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pruneExpiredLocked(s.currentTime()) {
		if err := s.persistLocked(); err != nil {
			s.logger.Warn("MCP Events persist failed", "error", err)
		}
	}
	s.syncStateLocked(ctx)
}

// ReleaseIdleHold releases any active daemon idle hold.
func (s *Service) ReleaseIdleHold() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseIdleHoldLocked()
}

// syncStateLocked keeps scan state and the daemon idle hold aligned with s.subs.
// Caller holds s.mu.
func (s *Service) syncStateLocked(ctx context.Context) {
	if len(s.subs) == 0 {
		if s.scanInitialized {
			s.scanInitialized = false
			s.scanCursor = store.ChangedMessagesCursor{}
			s.scanEpoch++
		}
		s.releaseIdleHoldLocked()
		return
	}
	if s.idleHold != nil && s.releaseIdle == nil {
		if release, ok := s.idleHold.BeginMaintenanceWorkContext(ctx); ok {
			s.releaseIdle = release
		}
	}
}

func (s *Service) releaseIdleHoldLocked() {
	if s.releaseIdle != nil {
		release := s.releaseIdle
		s.releaseIdle = nil
		release()
	}
}

func (s *Service) currentTime() time.Time {
	if s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func subscriptionID(key string, incomingOnly bool, endpoint string) string {
	sum := sha256.Sum256([]byte(
		EventName + "\x00" +
			key + "\x00" +
			strconv.FormatBool(incomingOnly) + "\x00" +
			endpoint,
	))
	return hex.EncodeToString(sum[:16])
}

func newPendingPing(ts time.Time) *pendingPing {
	var raw [32]byte
	_, _ = rand.Read(raw[:])
	return &pendingPing{
		WebhookID: "msg_" + hex.EncodeToString(raw[:16]),
		EventID:   "evt_" + hex.EncodeToString(raw[16:]),
		Timestamp: ts.UTC(),
	}
}

func (sub *subscription) queuePing(pingTime, now time.Time) {
	sub.pending = newPendingPing(pingTime)
	sub.nextAttemptAt = now
}

func (s *Service) loadState() error {
	raw, err := os.ReadFile(s.statePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read MCP Events state: %w", err)
	}
	if len(raw) > maxStateFileBytes {
		return errors.New("MCP Events state file exceeds size limit")
	}
	var persisted stateFile
	if err := json.Unmarshal(raw, &persisted, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("decode MCP Events state: %w", err)
	}
	if persisted.Version != stateFileVersion {
		return fmt.Errorf("unsupported MCP Events state version %d", persisted.Version)
	}
	now := s.currentTime()
	for _, item := range persisted.Subscriptions {
		key := (MCPEventsArguments{ConversationID: storedSelector(item.ConversationID), PersonID: storedSelector(item.PersonID), SourceID: storedSelector(item.SourceID)}).selectorKey()
		if !now.Before(item.ExpiresAt) || key == "" || item.URL == "" {
			continue
		}
		if ValidateCallbackURL(item.URL) != nil || len(item.Secret) < 24 || len(item.Secret) > 64 {
			continue
		}
		item.ID = subscriptionID(key, item.IncomingOnly, item.URL)
		item.ExpiresAt = item.ExpiresAt.UTC()
		s.subs[item.ID] = &subscription{persistedSubscription: item}
	}
	return nil
}

// initScanCursorLocked establishes the shared scan cursor and queues one startup
// ping for each active restored subscription that does not yet have a baseline.
// Caller holds s.mu.
func (s *Service) initScanCursorLocked(completeThrough, pingTime, now time.Time) {
	s.scanCursor = store.ChangedMessagesFrom(completeThrough)
	s.scanInitialized = true
	s.scanEpoch++
	for _, sub := range s.subs {
		if !now.Before(sub.ExpiresAt) || !sub.startAt.IsZero() {
			continue
		}
		sub.startAt = completeThrough
		if sub.pending == nil {
			sub.queuePing(pingTime, now)
		}
	}
}

// cursorPastStart reports whether cursor has already advanced past
// store.ChangedMessagesFrom(startAt), including mid-timestamp pagination.
func cursorPastStart(cursor store.ChangedMessagesCursor, startAt time.Time) bool {
	if cursor.At().After(startAt) {
		return true
	}
	_, hasAfter := cursor.AfterID()
	return cursor.At().Equal(startAt) && hasAfter
}

// persistLocked writes the static subscription table atomically. Caller holds s.mu.
func (s *Service) persistLocked() error {
	if s.statePath == "" {
		return nil
	}
	out := stateFile{
		Version:       stateFileVersion,
		Subscriptions: make([]persistedSubscription, 0, len(s.subs)),
	}
	for _, sub := range s.subs {
		out.Subscriptions = append(out.Subscriptions, sub.persistedSubscription)
	}
	slices.SortFunc(out.Subscriptions, func(a, b persistedSubscription) int {
		return cmp.Compare(a.ID, b.ID)
	})
	data, err := json.Marshal(out)
	if err != nil {
		return fmt.Errorf("encode MCP Events state: %w", err)
	}
	if err := fileutil.SecureMkdirAll(filepath.Dir(s.statePath), 0o700); err != nil {
		return fmt.Errorf("create MCP Events state directory: %w", err)
	}
	if err := s.replaceFile(s.statePath, data, 0o600); err != nil {
		return fmt.Errorf("write MCP Events state: %w", err)
	}
	return nil
}

// commitLocked persists s.subs, running undo only if the state file was NOT published.
// Caller holds s.mu.
func (s *Service) commitLocked(undo func()) error {
	if err := s.persistLocked(); err != nil {
		if !errors.Is(err, atomicfile.ErrPublished) && undo != nil {
			undo()
		}
		s.logger.Warn("MCP Events persist failed", "error", err)
		return failure(http.StatusServiceUnavailable, "store_unavailable")
	}
	return nil
}

// pruneExpiredLocked drops expired subscriptions and reports whether any were removed.
// Caller holds s.mu.
func (s *Service) pruneExpiredLocked(now time.Time) bool {
	removed := false
	for id, sub := range s.subs {
		if !now.Before(sub.ExpiresAt) {
			delete(s.subs, id)
			removed = true
		}
	}
	if len(s.subs) == 0 && s.scanInitialized {
		s.scanInitialized = false
		s.scanCursor = store.ChangedMessagesCursor{}
		s.scanEpoch++
	}
	return removed
}

func (sub *subscription) result() MCPEventsSubscribeResult {
	return MCPEventsSubscribeResult{
		ID:            sub.ID,
		RefreshBefore: sub.ExpiresAt,
	}
}

func (s *Service) refreshLocked(existing *subscription, secret []byte, expiresAt, now time.Time) (MCPEventsSubscribeResult, error) {
	saved := *existing
	if !bytes.Equal(existing.Secret, secret) {
		existing.prevSecret = existing.Secret
		existing.prevUntil = now.Add(secretRotationGrace)
		existing.Secret = secret
	}
	existing.ExpiresAt = expiresAt.UTC()
	if err := s.commitLocked(func() { *existing = saved }); err != nil {
		return MCPEventsSubscribeResult{}, err
	}
	return existing.result(), nil
}

// Subscribe creates or idempotently refreshes an event subscription.
// Refresh skips endpoint verification and preserves pending delivery state.
func (s *Service) Subscribe(ctx context.Context, req MCPEventsSubscribeRequest) (MCPEventsSubscribeResult, error) {
	var zero MCPEventsSubscribeResult
	if !s.Enabled() {
		return zero, failure(http.StatusServiceUnavailable, "disabled")
	}
	secret, ttl, err := validateSubscribe(req)
	if err != nil {
		return zero, err
	}
	incoming := req.Arguments.Incoming()
	id := subscriptionID(req.Arguments.selectorKey(), incoming, req.Delivery.URL)

	// Fast path: check for existing active subscription (refresh) or cap exhaustion.
	s.mu.Lock()
	now := s.currentTime()
	if s.pruneExpiredLocked(now) {
		_ = s.persistLocked()
	}
	if existing, ok := s.subs[id]; ok {
		res, refreshErr := s.refreshLocked(existing, secret, now.Add(ttl), now)
		// Use WithoutCancel so a client disconnecting right after persisting still updates the daemon idle hold.
		s.syncStateLocked(context.WithoutCancel(ctx))
		s.mu.Unlock()
		return res, refreshErr
	}
	s.syncStateLocked(context.WithoutCancel(ctx))
	if len(s.subs) >= s.maxSubs {
		s.mu.Unlock()
		return zero, failure(http.StatusTooManyRequests, "subscriptions")
	}
	s.mu.Unlock()

	// Resolve new targets before sending a challenge. Refreshes keep the original ID.
	var sourceCreatedAt time.Time
	var uid string
	var participants []int64
	args := req.Arguments
	switch {
	case args.PersonID != nil:
		var person *store.Person
		person, err = s.store.GetPersonContext(ctx, *args.PersonID)
		if errors.Is(err, store.ErrPersonNotFound) {
			return zero, failure(http.StatusNotFound, "person")
		}
		if err == nil {
			uid, participants = person.VCardUID, person.ParticipantIDs
		}
	case args.SourceID != nil:
		var src *store.Source
		src, err = s.store.GetSourceByIDContext(ctx, *args.SourceID)
		if err == nil {
			sourceCreatedAt = src.CreatedAt
		}
		if errors.Is(err, store.ErrSourceNotFound) {
			return zero, failure(http.StatusNotFound, "source")
		}
	default:
		var exists bool
		exists, err = s.store.ConversationExistsContext(ctx, *args.ConversationID)
		if err == nil && !exists {
			return zero, failure(http.StatusNotFound, "conversation")
		}
	}
	if err != nil {
		return zero, failure(http.StatusServiceUnavailable, "store_unavailable")
	}
	headPage, err := s.store.ListChangedMessages(ctx, store.ChangedMessagesCursor{}, 1)
	if err != nil || headPage.CompleteThrough.IsZero() {
		return zero, failure(http.StatusServiceUnavailable, "store_unavailable")
	}

	if !s.verifyLimiter.Allow() {
		return zero, failure(http.StatusTooManyRequests, "verification")
	}
	if category := s.client.verifyCallback(ctx, req.Delivery.URL, id, secret); category != "" {
		return zero, failure(http.StatusBadGateway, category)
	}

	// Commit under lock.
	s.mu.Lock()
	defer func() {
		// Use WithoutCancel so a client disconnecting right after persisting does not skip the daemon idle hold.
		s.syncStateLocked(context.WithoutCancel(ctx))
		s.mu.Unlock()
	}()
	now = s.currentTime()
	s.pruneExpiredLocked(now)
	if existing, ok := s.subs[id]; ok {
		return s.refreshLocked(existing, secret, now.Add(ttl), now)
	}
	if len(s.subs) >= s.maxSubs {
		return zero, failure(http.StatusTooManyRequests, "subscriptions")
	}
	sub := &subscription{
		persistedSubscription: persistedSubscription{
			ID:              id,
			PersonID:        selectorValue(req.Arguments.PersonID),
			PersonUID:       uid,
			SourceCreatedAt: sourceCreatedAt,
			SourceID:        selectorValue(req.Arguments.SourceID),
			ConversationID:  selectorValue(req.Arguments.ConversationID),
			IncomingOnly:    incoming,
			URL:             req.Delivery.URL,
			Secret:          secret,
			ExpiresAt:       now.Add(ttl).UTC(),
		},
		participants: participants,
		startAt:      headPage.CompleteThrough,
	}
	s.subs[id] = sub
	err = s.commitLocked(func() { delete(s.subs, id) })
	if s.subs[id] == sub {
		if !s.scanInitialized {
			s.initScanCursorLocked(headPage.CompleteThrough, now, now)
		} else if cursorPastStart(s.scanCursor, headPage.CompleteThrough) {
			// The shared scan moved past headPage (including mid-timestamp pagination) while callback
			// verification ran; queue a catch-up ping so messages arriving during verification are not missed.
			sub.queuePing(now, now)
		}
	}
	if err != nil {
		return zero, err
	}
	return sub.result(), nil
}

// Unsubscribe removes a subscription by (name, arguments, delivery.url). Idempotent.
func (s *Service) Unsubscribe(ctx context.Context, req MCPEventsUnsubscribeRequest) error {
	if !s.Enabled() {
		return failure(http.StatusServiceUnavailable, "disabled")
	}
	if err := validateUnsubscribe(req); err != nil {
		return err
	}
	id := subscriptionID(req.Arguments.selectorKey(), req.Arguments.Incoming(), req.Delivery.URL)
	s.mu.Lock()
	defer func() {
		// Use WithoutCancel so a client disconnecting after removal still updates the daemon idle hold.
		s.syncStateLocked(context.WithoutCancel(ctx))
		s.mu.Unlock()
	}()
	removedExpired := s.pruneExpiredLocked(s.currentTime())
	prev, existed := s.subs[id]
	if !existed {
		if removedExpired {
			return s.commitLocked(nil)
		}
		return nil
	}
	delete(s.subs, id)
	return s.commitLocked(func() { s.subs[id] = prev })
}

// Run polls for archive changes and delivers webhook pings until ctx is canceled.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	if !s.Enabled() {
		return
	}
	if interval <= 0 {
		interval = DefaultPollInterval
	}
	defer s.ReleaseIdleHold()
	// Deliver any startup pings without waiting for the first tick.
	if err := s.RunPass(ctx); err != nil && ctx.Err() == nil {
		s.logger.Warn("MCP Events pass failed", "error", err)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.RunPass(ctx); err != nil && ctx.Err() == nil {
				s.logger.Warn("MCP Events pass failed", "error", err)
			}
		}
	}
}

// RunPass scans the change feed once and delivers all due webhook pings.
// Not safe for concurrent calls; owned by the single Run goroutine.
func (s *Service) RunPass(ctx context.Context) error {
	if !s.Enabled() {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	s.mu.Lock()
	now := s.currentTime()
	if s.pruneExpiredLocked(now) {
		if err := s.persistLocked(); err != nil {
			s.logger.Warn("MCP Events persist failed", "error", err)
		}
	}
	s.syncStateLocked(ctx)
	if len(s.subs) == 0 {
		s.mu.Unlock()
		return nil
	}
	initialized := s.scanInitialized
	cursor := s.scanCursor
	epoch := s.scanEpoch
	s.mu.Unlock()

	if err := s.scanArchive(ctx, initialized, cursor, epoch); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.logger.Warn("MCP Events scan failed", "error", err)
		// Still attempt any already-queued/startup pings below.
	}

	tasks := s.collectDueDeliveries()
	if len(tasks) == 0 {
		return nil
	}
	s.executeDeliveries(ctx, tasks)
	return ctx.Err()
}

func (s *Service) scanArchive(ctx context.Context, initialized bool, cursor store.ChangedMessagesCursor, epoch uint64) error {
	if !initialized {
		page, err := s.store.ListChangedMessages(ctx, store.ChangedMessagesCursor{}, 1)
		if err != nil {
			return err
		}
		if page.CompleteThrough.IsZero() {
			return nil
		}
		now := s.currentTime()
		pingTime := page.ServerTime
		if pingTime.IsZero() {
			pingTime = now
		}
		s.mu.Lock()
		if !s.scanInitialized && s.scanEpoch == epoch && len(s.subs) > 0 {
			s.initScanCursorLocked(page.CompleteThrough, pingTime, now)
		}
		s.mu.Unlock()
		return nil
	}

	for range s.maxScanPages {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		page, err := s.store.ListChangedMessages(ctx, cursor, s.scanBatch+1)
		if err != nil {
			return err
		}
		examined := min(len(page.Messages), s.scanBatch)
		hasMore := len(page.Messages) > s.scanBatch
		nextCursor := cursor
		if examined > 0 {
			if err := s.refreshPeople(ctx); err != nil {
				return err
			}
			last := page.Messages[examined-1]
			nextCursor = store.ChangedMessagesAfter(last.ContentChangedAt, last.ID)
		}
		if !hasMore && !page.CompleteThrough.IsZero() &&
			(page.CompleteThrough.After(nextCursor.At()) || cursor.At().After(page.ServerTime)) {
			nextCursor = store.ChangedMessagesFrom(page.CompleteThrough)
		}

		now := s.currentTime()
		pingTime := page.ServerTime
		if pingTime.IsZero() {
			pingTime = now
		}

		s.mu.Lock()
		if !s.scanInitialized || s.scanEpoch != epoch || len(s.subs) == 0 {
			s.mu.Unlock()
			return nil
		}
		s.scanCursor = nextCursor
		for _, msg := range page.Messages[:examined] {
			if !isRecentLiveMessage(msg, now) {
				continue
			}
			for _, sub := range s.subs {
				if !now.Before(sub.ExpiresAt) {
					continue
				}
				if !sub.startAt.IsZero() && msg.ContentChangedAt.Before(sub.startAt) {
					continue
				}
				if !sub.matches(msg) {
					continue
				}
				if sub.pending == nil {
					sub.queuePing(pingTime, now)
				} else {
					sub.dirty = true
				}
			}
		}
		s.mu.Unlock()

		cursor = nextCursor
		if !hasMore {
			return nil
		}
	}
	return nil
}

func (sub *subscription) matches(msg store.ChangedMessage) bool {
	return msg.Matches(sub.PersonID != 0, sub.participants, selectorIDs(sub.SourceID), selectorIDs(sub.ConversationID), sub.IncomingOnly)
}

func selectorIDs(id int64) []int64 {
	if id == 0 {
		return nil
	}
	return []int64{id}
}

func storedSelector(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}

func selectorValue(id *int64) int64 {
	if id == nil {
		return 0
	}
	return *id
}

// Snapshot immutable targets so store reads never hold the subscription lock.
func (s *Service) refreshPeople(ctx context.Context) error {
	s.mu.Lock()
	type watch struct {
		sub *subscription
		id  int64
		uid string
	}
	var people []watch
	for _, sub := range s.subs {
		if sub.PersonID != 0 {
			people = append(people, watch{sub, sub.PersonID, sub.PersonUID})
		}
	}
	s.mu.Unlock()
	for _, w := range people {
		ids, err := s.personParticipants(ctx, w.id, w.uid)
		if errors.Is(err, store.ErrPersonNotFound) {
			ids = nil
		} else if err != nil {
			return err
		}
		s.mu.Lock()
		w.sub.participants = ids
		s.mu.Unlock()
	}
	return nil
}

func (s *Service) personParticipants(ctx context.Context, id int64, uid string) ([]int64, error) {
	person, err := s.store.GetPersonContext(ctx, id)
	if errors.Is(err, store.ErrPersonNotFound) && uid != "" {
		alias, aliasErr := s.store.ResolveRetiredPersonUIDContext(ctx, uid)
		if errors.Is(aliasErr, store.ErrPersonUIDAliasNotFound) {
			return nil, store.ErrPersonNotFound
		}
		if aliasErr != nil {
			return nil, aliasErr
		}
		if alias.SurvivingPersonID == nil {
			return nil, store.ErrPersonNotFound
		}
		person, err = s.store.GetPersonContext(ctx, *alias.SurvivingPersonID)
	}
	if err != nil {
		return nil, err
	}
	return person.ParticipantIDs, nil
}

// isRecentLiveMessage keeps historical imports and deletions silent.
// Uses coalesce(ReceivedAt, InternalDate, SentAt) and never ContentChangedAt.
func isRecentLiveMessage(msg store.ChangedMessage, now time.Time) bool {
	if msg.DeletedAt != nil || msg.DeletedFromSourceAt != nil {
		return false
	}
	ts := msg.ReceivedAt
	if ts == nil {
		ts = msg.InternalDate
	}
	if ts == nil {
		ts = msg.SentAt
	}
	return ts != nil && !ts.Before(now.Add(-maxMessageAge))
}

func (s *Service) collectDueDeliveries() []deliveryTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.currentTime()
	var tasks []deliveryTask
	for _, sub := range s.subs {
		if !now.Before(sub.ExpiresAt) || sub.pending == nil || now.Before(sub.nextAttemptAt) {
			continue
		}
		tasks = append(tasks, deliveryTask{sub: sub, ping: *sub.pending})
	}
	return tasks
}

func (s *Service) executeDeliveries(ctx context.Context, tasks []deliveryTask) {
	sem := make(chan struct{}, maxConcurrentDeliveries)
	var wg sync.WaitGroup
	for _, task := range tasks {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			s.deliverOne(ctx, task)
		})
	}
	wg.Wait()
}

func (s *Service) deliverOne(ctx context.Context, task deliveryTask) {
	// Read live credentials after acquiring a delivery slot so secret rotation
	// during queueing signs with the current secret and still-valid previous secret.
	s.mu.Lock()
	id := task.sub.ID
	now := s.currentTime()
	if s.subs[id] != task.sub || !now.Before(task.sub.ExpiresAt) {
		s.mu.Unlock()
		return
	}
	sourceID, createdAt := task.sub.SourceID, task.sub.SourceCreatedAt
	endpoint := task.sub.URL
	secret := task.sub.Secret
	var prevSecret []byte
	if len(task.sub.prevSecret) > 0 && now.Before(task.sub.prevUntil) {
		prevSecret = task.sub.prevSecret
	}
	s.mu.Unlock()

	// Check at delivery so restored startup pings and retries are covered too.
	if sourceID != 0 {
		src, err := s.store.GetSourceByIDContext(ctx, sourceID)
		if errors.Is(err, store.ErrSourceNotFound) || (err == nil && !src.CreatedAt.Equal(createdAt)) {
			s.mu.Lock()
			task.sub.pending = nil
			task.sub.dirty = false
			s.mu.Unlock()
			return
		}
		if err != nil {
			return
		}
	}

	body, err := json.Marshal(struct {
		EventID   string            `json:"eventId"`
		Name      string            `json:"name"`
		Timestamp time.Time         `json:"timestamp"`
		Data      map[string]string `json:"data"`
		Cursor    *string           `json:"cursor"`
	}{
		EventID:   task.ping.EventID,
		Name:      EventName,
		Timestamp: task.ping.Timestamp,
		Data:      map[string]string{"subscription_id": id},
		Cursor:    nil,
	})
	var category string
	var status int
	if err != nil {
		category = categoryChallengeFailed
	} else {
		category, status, _ = s.client.post(ctx, endpoint, task.ping.WebhookID, id, secret, prevSecret, body)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.subs[id] != task.sub {
		return
	}
	now = s.currentTime()
	switch {
	case category == "", status == http.StatusGone, status == http.StatusRequestEntityTooLarge:
		// SEP-3415: 2xx completes delivery; 410 and 413 drop this single ping while keeping the subscription active.
		task.sub.failures = 0
		task.sub.pending = nil
		if task.sub.dirty {
			task.sub.dirty = false
			task.sub.queuePing(now, now)
		}
	default:
		task.sub.failures++
		task.sub.nextAttemptAt = now.Add(backoffDelay(task.sub.failures))
		s.logger.Warn("MCP Events delivery failed",
			"subscription_id", id,
			"category", category,
			"failures", task.sub.failures)
	}
}

func backoffDelay(failures int) time.Duration {
	shift := min(max(failures-1, 0), 10)
	delay := initialBackoff << shift
	return min(delay, maxBackoff)
}
