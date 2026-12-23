package reddit

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"go.kenn.io/msgvault/internal/messageimport"
	"go.kenn.io/msgvault/internal/store"
	"regexp"
	"strings"
	"time"
)

const (
	SourceType        = "subreddit"
	SourceIdentifier  = "subreddits"
	SourceDisplayName = "Subreddits"
	MessageType       = "reddit_post"
	metadataKey       = "subreddit"
)

var subredditName = regexp.MustCompile(`^[a-z0-9_]{2,21}$`)

// NormalizeSubreddit returns the canonical conversation name.
func NormalizeSubreddit(raw string) (string, error) {
	name := strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), "/"), "r/")
	if !subredditName.MatchString(name) || strings.HasPrefix(name, "u_") {
		return "", fmt.Errorf("%q: not a subreddit name; expected r/<name> of 2-21 letters, digits or underscores", raw)
	}
	switch name {
	case "all", "popular", "friends", "mod", "random", "randnsfw":
		return "", fmt.Errorf("%q: expected a public subreddit, not a special listing", raw)
	}
	return "r/" + name, nil
}

// SubredditState is the follow record and last completed scan's overlap.
type SubredditState struct {
	Name      string     `json:"name"`
	AddedAt   *time.Time `json:"added_at,omitempty"`
	RemovedAt *time.Time `json:"removed_at,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	LastError string     `json:"last_error,omitempty"`
	Recent    []string   `json:"recent,omitempty"`
}

func (s SubredditState) Followed() bool { return s.RemovedAt == nil }

// SubredditRegistry owns follows stored in conversation metadata.
type SubredditRegistry struct{ store *store.Store }

func NewSubredditRegistry(st *store.Store) *SubredditRegistry { return &SubredditRegistry{st} }
func (r *SubredditRegistry) Source(ctx context.Context) (*store.Source, error) {
	source, err := r.store.GetOrCreateSourceContext(ctx, SourceType, SourceIdentifier)
	if err != nil {
		return nil, err
	}
	if !source.DisplayName.Valid || source.DisplayName.String == "" {
		if err := r.store.UpdateSourceDisplayNameContext(ctx, source.ID, SourceDisplayName); err != nil {
			return nil, err
		}
		source.DisplayName = sql.NullString{String: SourceDisplayName, Valid: true}
	}
	return source, nil
}
func (r *SubredditRegistry) update(ctx context.Context, source *store.Source, name string, change func(*SubredditState)) (state SubredditState, err error) {
	id, err := r.store.EnsureConversationWithTypeContext(ctx, source.ID, name, messageimport.ConversationType, name)
	if err != nil {
		return state, err
	}
	err = r.store.UpdateConversationMetadataKeyContext(ctx, id, metadataKey, func(raw jsontext.Value) (jsontext.Value, error) {
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &state); err != nil {
				return nil, err
			}
		}
		state.Name = name
		change(&state)
		return json.Marshal(state)
	})
	return state, err
}
func (r *SubredditRegistry) Add(ctx context.Context, raw string) (SubredditState, error) {
	name, err := NormalizeSubreddit(raw)
	if err != nil {
		return SubredditState{}, err
	}
	source, err := r.Source(ctx)
	if err != nil {
		return SubredditState{}, err
	}
	return r.update(ctx, source, name, func(s *SubredditState) {
		if s.AddedAt == nil {
			now := time.Now().UTC()
			s.AddedAt = &now
		}
		s.RemovedAt = nil
	})
}
func (r *SubredditRegistry) Remove(ctx context.Context, raw string) (SubredditState, error) {
	name, err := NormalizeSubreddit(raw)
	if err != nil {
		return SubredditState{}, err
	}
	list, err := r.List(ctx)
	if err != nil {
		return SubredditState{}, err
	}
	for _, state := range list {
		if state.Name == name && state.Followed() {
			source, err := r.Source(ctx)
			if err != nil {
				return SubredditState{}, err
			}
			return r.update(ctx, source, name, func(s *SubredditState) { now := time.Now().UTC(); s.RemovedAt = &now })
		}
	}
	return SubredditState{}, fmt.Errorf("%s is not followed", name)
}
func (r *SubredditRegistry) List(ctx context.Context) ([]SubredditState, error) {
	source, err := r.store.GetSourceByTypeAndIdentifier(ctx, SourceType, SourceIdentifier)
	if errors.Is(err, store.ErrSourceNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ids, err := r.store.ListSourceConversationIDsContext(ctx, source.ID)
	if err != nil {
		return nil, err
	}
	metadata, err := r.store.ConversationMetadataBatchContext(ctx, source.ID, ids)
	if err != nil {
		return nil, err
	}
	var result []SubredditState
	for _, id := range ids {
		var object map[string]jsontext.Value
		if !metadata[id].Valid {
			continue
		}
		if err := json.Unmarshal([]byte(metadata[id].String), &object); err != nil {
			return nil, err
		}
		if raw, ok := object[metadataKey]; ok {
			var state SubredditState
			if err := json.Unmarshal(raw, &state); err != nil {
				return nil, err
			}
			result = append(result, state)
		}
	}
	return result, nil
}
