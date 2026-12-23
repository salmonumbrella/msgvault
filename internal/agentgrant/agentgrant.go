package agentgrant

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

type Permission string

const (
	PermissionVerificationRead  Permission = "verification.read"
	PermissionSearchRead        Permission = "search.read"
	PermissionMessageRead       Permission = "message.read"
	PermissionMessageArchive    Permission = "message.archive"
	PermissionAttachmentRead    Permission = "attachment.read"
	PermissionStatsRead         Permission = "stats.read"
	PermissionDraftCreate       Permission = "draft.create"
	PermissionDraftEdit         Permission = "draft.edit"
	PermissionDraftDelete       Permission = "draft.delete"
	PermissionCalendarRead      Permission = "calendar.read"
	PermissionCalendarEventRead Permission = "calendar.event.read"
	PermissionCalendarWrite     Permission = "calendar.write"
	PermissionCalendarInvite    Permission = "calendar.invite"
)

var knownPermissions = map[string]Permission{
	string(PermissionMessageArchive):    PermissionMessageArchive,
	string(PermissionVerificationRead):  PermissionVerificationRead,
	string(PermissionSearchRead):        PermissionSearchRead,
	string(PermissionMessageRead):       PermissionMessageRead,
	string(PermissionAttachmentRead):    PermissionAttachmentRead,
	string(PermissionStatsRead):         PermissionStatsRead,
	string(PermissionDraftCreate):       PermissionDraftCreate,
	string(PermissionDraftEdit):         PermissionDraftEdit,
	string(PermissionDraftDelete):       PermissionDraftDelete,
	string(PermissionCalendarRead):      PermissionCalendarRead,
	string(PermissionCalendarEventRead): PermissionCalendarEventRead,
	string(PermissionCalendarWrite):     PermissionCalendarWrite,
	string(PermissionCalendarInvite):    PermissionCalendarInvite,
}

func KnownPermission(s string) (Permission, bool) {
	p, ok := knownPermissions[s]
	return p, ok
}

// SourceRef matches Type and Identifier across re-adds; ID is diagnostic only.
type SourceRef struct {
	ID         int64    `json:"id"`
	Type       string   `json:"type"`
	Identifier string   `json:"identifier"`
	SenderKeys []string `json:"sender_keys"`
	// IncomingSenderKeys limits incoming From envelopes; empty permits all senders.
	IncomingSenderKeys []string `json:"incoming_senders"`
}

type Grant struct {
	Persisted   bool
	ID          string
	Label       string
	Permissions []Permission
	Sources     []SourceRef
	CreatedAt   time.Time
	ExpiresAt   time.Time
}

func (g Grant) HasPermission(p Permission) bool {
	return slices.Contains(g.Permissions, p)
}

// Allows returns true only when p is in the grant AND some SourceRef matches Type and Identifier.
func (g Grant) Allows(p Permission, src SourceRef) bool {
	return g.HasPermission(p) && g.MatchesSource(src)
}

// MatchingSource returns the granted source with the same type and identifier.
func (g Grant) MatchingSource(src SourceRef) (SourceRef, bool) {
	for _, source := range g.Sources {
		if source.Type == src.Type && source.Identifier == src.Identifier {
			return source, true
		}
	}
	return SourceRef{}, false
}

func (g Grant) MatchesSource(src SourceRef) bool {
	_, ok := g.MatchingSource(src)
	return ok
}

// AllowsSender reports whether the grant permits one canonical sender on a
// source. An empty SenderKeys set grants no sender authority.
func (g Grant) AllowsSender(p Permission, src SourceRef, senderKey string) bool {
	if senderKey == "" || !g.HasPermission(p) {
		return false
	}
	source, ok := g.MatchingSource(src)
	return ok && slices.Contains(source.SenderKeys, senderKey)
}

func cloneGrant(g Grant) Grant {
	clone := Grant{
		Persisted:   g.Persisted,
		ID:          g.ID,
		Label:       g.Label,
		Permissions: append([]Permission(nil), g.Permissions...),
		CreatedAt:   g.CreatedAt,
		ExpiresAt:   g.ExpiresAt,
		Sources:     make([]SourceRef, len(g.Sources)),
	}
	for i, source := range g.Sources {
		clone.Sources[i] = SourceRef{
			ID:                 source.ID,
			Type:               source.Type,
			Identifier:         source.Identifier,
			SenderKeys:         append([]string(nil), source.SenderKeys...),
			IncomingSenderKeys: append([]string(nil), source.IncomingSenderKeys...),
		}
	}
	return clone
}

const secretBytes = 32
const secretPrefix = "mva1_"

type Store interface {
	SaveAgentGrant(ctx context.Context, row Record) error
	ListAgentGrants(ctx context.Context) ([]Record, error)
	DeleteAgentGrant(ctx context.Context, id string) error
}

type Record struct {
	Grant

	Digest [32]byte
}

type Registry struct {
	store   Store
	mu      sync.Mutex
	entries map[string]Record // keyed by grant ID
}

func NewRegistry() *Registry {
	return &Registry{entries: make(map[string]Record)}
}

// Load attaches the archive before serving requests. Keep it attached even on
// failure so the owner can revoke an unreadable grant by ID.
func (r *Registry) Load(ctx context.Context, store Store) error {
	r.store = store
	rows, err := store.ListAgentGrants(ctx)
	live := make(map[string]Record, len(rows))
	for _, row := range rows {
		if !row.ExpiresAt.IsZero() && !time.Now().Before(row.ExpiresAt) {
			err = errors.Join(err, store.DeleteAgentGrant(ctx, row.ID))
			continue
		}
		live[row.ID] = row
	}
	r.entries = live
	return err
}

var ErrPersist = errors.New("cannot save agent grant")

func (r *Registry) IssuePersisted(ctx context.Context, label string, perms []Permission, sources []SourceRef, expires time.Time) (string, string, Grant, error) {
	// SQLite cannot round-trip a five-digit UTC year.
	if expires.UTC().Year() > 9999 {
		return "", "", Grant{}, errors.New("agentgrant: saved expiry must be before year 10000 UTC")
	}
	if r.store == nil {
		return "", "", Grant{}, ErrPersist
	}
	return r.issue(label, perms, sources, expires, func(row Record) error { return r.store.SaveAgentGrant(ctx, row) })
}

// Issue creates a grant; a zero expiry keeps it valid until revoked or restart.
func (r *Registry) Issue(label string, perms []Permission, sources []SourceRef, expires time.Time) (id, secret string, g Grant, err error) {
	return r.issue(label, perms, sources, expires, nil)
}

func (r *Registry) issue(label string, perms []Permission, sources []SourceRef, expires time.Time, save func(Record) error) (id, secret string, g Grant, err error) {
	if !expires.IsZero() && !expires.After(time.Now()) {
		return "", "", Grant{}, errors.New("agentgrant: expiry must be in the future")
	}

	if label == "" {
		return "", "", Grant{}, errors.New("agentgrant: label must not be empty")
	}
	if len(perms) == 0 {
		return "", "", Grant{}, errors.New("agentgrant: permission set must not be empty")
	}
	if len(sources) == 0 {
		return "", "", Grant{}, errors.New("agentgrant: source set must not be empty")
	}
	// validate perms
	for _, p := range perms {
		if p == "*" || string(p) == "" {
			return "", "", Grant{}, fmt.Errorf("agentgrant: invalid permission %q", p)
		}
		if _, ok := knownPermissions[string(p)]; !ok {
			return "", "", Grant{}, fmt.Errorf("agentgrant: unknown permission %q", p)
		}
	}
	// validate sources
	seen := make(map[string]struct{})
	for _, s := range sources {
		if s.ID <= 0 {
			return "", "", Grant{}, fmt.Errorf("agentgrant: source ID must be positive, got %d", s.ID)
		}
		if s.Type == "" {
			return "", "", Grant{}, errors.New("agentgrant: source Type must not be empty")
		}
		if s.Identifier == "" {
			return "", "", Grant{}, errors.New("agentgrant: source Identifier must not be empty")
		}
		key := s.Type + "\x00" + s.Identifier
		if _, dup := seen[key]; dup {
			return "", "", Grant{}, fmt.Errorf("agentgrant: duplicate source (Type=%q, Identifier=%q)", s.Type, s.Identifier)
		}
		seen[key] = struct{}{}
	}

	// generate ID
	var idBuf [16]byte
	if _, err = rand.Read(idBuf[:]); err != nil {
		return "", "", Grant{}, fmt.Errorf("agentgrant: generate id: %w", err)
	}
	id = base64.RawURLEncoding.EncodeToString(idBuf[:])

	// generate secret
	var secretBuf [secretBytes]byte
	if _, err = rand.Read(secretBuf[:]); err != nil {
		return "", "", Grant{}, fmt.Errorf("agentgrant: generate secret: %w", err)
	}
	secretPlain := secretPrefix + base64.RawURLEncoding.EncodeToString(secretBuf[:])
	digest := sha256.Sum256([]byte(secretPlain))

	g = Grant{
		ID:          id,
		Label:       label,
		Permissions: append([]Permission(nil), perms...),
		Sources:     append([]SourceRef(nil), sources...),
		CreatedAt:   time.Now(),
		ExpiresAt:   expires,
	}

	g.Persisted = save != nil
	row := Record{Grant: cloneGrant(g), Digest: digest}
	if save != nil {
		if err := save(row); err != nil {
			return "", "", Grant{}, fmt.Errorf("%w: %w", ErrPersist, err)
		}
	}
	r.mu.Lock()
	r.entries[id] = row
	r.mu.Unlock()

	return id, secretPlain, cloneGrant(g), nil
}

func (r *Registry) Lookup(secret string) (Grant, bool) {
	digest := sha256.Sum256([]byte(secret))

	r.mu.Lock()
	defer r.mu.Unlock()

	for _, e := range r.entries {
		if subtle.ConstantTimeCompare(digest[:], e.Digest[:]) == 1 && (e.ExpiresAt.IsZero() || time.Now().Before(e.ExpiresAt)) {
			return cloneGrant(e.Grant), true
		}
	}
	return Grant{}, false
}

// List returns every grant, including expired ones so the owner can revoke them.
func (r *Registry) List() []Grant {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Grant
	for _, e := range r.entries {
		out = append(out, cloneGrant(e.Grant))
	}
	return out
}

func (r *Registry) Revoke(ctx context.Context, id string) error {
	r.mu.Lock()
	row, ok := r.entries[id]
	delete(r.entries, id)
	r.mu.Unlock()
	// Retry failed deletes even after the in-memory entry is gone.
	if r.store != nil && (!ok || row.Persisted) {
		// Finish revocation after a disconnect so a restart cannot restore access.
		return r.store.DeleteAgentGrant(context.WithoutCancel(ctx), id)
	}
	return nil
}

func (r *Registry) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = make(map[string]Record)
}
