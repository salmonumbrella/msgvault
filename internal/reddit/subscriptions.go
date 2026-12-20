package reddit

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/messageimport"
	"go.kenn.io/msgvault/internal/store"
)

const (
	PublicSourceType = "reddit_public"
	PublicIdentifier = "subreddits"
)

var subredditName = regexp.MustCompile(`^[rR]/[A-Za-z0-9_]{2,21}$`)

func normalizeName(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	name := strings.ToLower(raw)
	switch name {
	case "r/all", "r/popular", "r/friends", "r/mod", "r/random", "r/randnsfw", "r/my":
	default:
		if subredditName.MatchString(raw) && !strings.HasPrefix(name, "r/u_") {
			return name, nil
		}
	}
	return "", errors.New("expected a single public subreddit such as r/golang")
}

type Subscription struct {
	Name      string    `json:"name"`
	CheckedAt time.Time `json:"checked_at,omitzero"`
	LastError string    `json:"last_error,omitempty"`
	Gap       bool      `json:"gap,omitempty"`
	Recent    []string  `json:"recent,omitempty"`
}

// List returns only active subscriptions. Removing one clears its key in
// conversation metadata, keeping the conversation and all archived posts.
func List(ctx context.Context, st *store.Store) ([]Subscription, error) {
	src, err := st.GetSourceByTypeAndIdentifier(ctx, PublicSourceType, PublicIdentifier)
	if errors.Is(err, store.ErrSourceNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := st.ListConversationMetadataContext(ctx, src.ID)
	if err != nil {
		return nil, err
	}
	var result []Subscription
	for _, row := range rows {
		obj, err := decodeMetadata(row.Metadata, "")
		if err != nil {
			return nil, err
		}
		if obj.Reddit != nil {
			result = append(result, *obj.Reddit)
		}
	}
	return result, nil
}

type metadata struct {
	Reddit *Subscription
	fields map[string]jsontext.Value
}

func decodeMetadata(raw sql.NullString, expected string) (metadata, error) {
	var obj metadata
	if raw.Valid && raw.String != "" {
		if err := json.Unmarshal([]byte(raw.String), &obj.fields); err != nil {
			return obj, err
		}
	}
	// Reject newer checkpoint fields while preserving unrelated keys.
	if data, ok := obj.fields["reddit"]; ok {
		if err := json.Unmarshal(data, &obj.Reddit, json.RejectUnknownMembers(true)); err != nil {
			return obj, err
		}
	}
	if sub := obj.Reddit; sub != nil {
		name, err := normalizeName(sub.Name)
		if err != nil || name != sub.Name || (expected != "" && expected != name) {
			return obj, errors.New("invalid stored subreddit")
		}
	}
	return obj, nil
}

func lookup(ctx context.Context, st *store.Store, name string) (int64, *Subscription, error) {
	src, err := st.GetSourceByTypeAndIdentifier(ctx, PublicSourceType, PublicIdentifier)
	if errors.Is(err, store.ErrSourceNotFound) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, err
	}
	rows, err := st.ConversationMetadataBatchContext(ctx, src.ID, []string{name})
	if err != nil {
		return 0, nil, err
	}
	obj, err := decodeMetadata(rows[name], name)
	return src.ID, obj.Reddit, err
}

func Remove(ctx context.Context, st *store.Store, raw string) error {
	name, err := normalizeName(raw)
	if err != nil {
		return err
	}
	id, sub, err := lookup(ctx, st, name)
	if err != nil {
		return err
	}
	if sub == nil {
		return fmt.Errorf("%s is not followed", name)
	}
	return save(ctx, st, id, name, nil)
}

func save(ctx context.Context, st *store.Store, sourceID int64, name string, sub *Subscription) error {
	id, err := st.EnsureConversationWithTypeContext(ctx, sourceID, name, messageimport.ConversationType, name)
	if err != nil {
		return err
	}
	old, err := st.GetConversationMetadataContext(ctx, id)
	if err != nil {
		return err
	}
	obj, err := decodeMetadata(old, name)
	if err != nil {
		return err
	}
	// A writer may have committed a post before its stats refresh failed.
	// A retry skips existing posts, so repair stats before saving progress.
	if sub != nil && sub.LastError == "" && (obj.Reddit == nil || obj.Reddit.LastError != "") {
		if err := st.RecomputeConversationStatsForConversationContext(ctx, id); err != nil {
			return err
		}
	}
	if sub == nil {
		delete(obj.fields, "reddit")
	} else {
		value, err := json.Marshal(sub)
		if err != nil {
			return err
		}
		if obj.fields == nil {
			obj.fields = make(map[string]jsontext.Value)
		}
		obj.fields["reddit"] = value
	}
	data, err := json.Marshal(obj.fields, json.Deterministic(true))
	if err != nil {
		return err
	}
	return st.SetConversationMetadataContext(ctx, id, sql.NullString{String: string(data), Valid: true})
}
