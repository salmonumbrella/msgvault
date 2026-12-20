package reddit

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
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
		if !row.Metadata.Valid || row.Metadata.String == "" {
			continue
		}
		var obj struct {
			Reddit *Subscription `json:"reddit"`
		}
		if err := json.Unmarshal([]byte(row.Metadata.String), &obj); err != nil {
			return nil, err
		}
		if obj.Reddit != nil {
			name, err := normalizeName(obj.Reddit.Name)
			if err != nil || name != obj.Reddit.Name {
				return nil, errors.New("invalid stored subreddit")
			}
			result = append(result, *obj.Reddit)
		}
	}
	return result, nil
}

func Remove(ctx context.Context, st *store.Store, raw string) error {
	name, err := normalizeName(raw)
	if err != nil {
		return err
	}
	src, err := st.GetSourceByTypeAndIdentifier(ctx, PublicSourceType, PublicIdentifier)
	if errors.Is(err, store.ErrSourceNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	ids, err := st.ListSourceConversationIDsContext(ctx, src.ID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if id == name {
			return save(ctx, st, src.ID, name, nil)
		}
	}
	return nil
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
	obj := map[string]jsontext.Value{}
	if old.Valid && old.String != "" {
		if err := json.Unmarshal([]byte(old.String), &obj); err != nil {
			return err
		}
	}
	if obj == nil {
		obj = make(map[string]jsontext.Value)
	}
	if sub == nil {
		delete(obj, "reddit")
	} else {
		value, err := json.Marshal(sub)
		if err != nil {
			return err
		}
		obj["reddit"] = value
	}
	data, err := json.Marshal(obj, json.Deterministic(true))
	if err != nil {
		return err
	}
	return st.SetConversationMetadataContext(ctx, id, sql.NullString{String: string(data), Valid: true})
}
