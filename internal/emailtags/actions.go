package emailtags

import (
	"crypto/rand"
	"strings"
)

const (
	Pending = "pending"
	Unknown = "unknown"
	Applied = "applied"
	Failed  = "failed"
)

type Action struct {
	Key               string   `json:"action_key"`
	MessageID         int64    `json:"message_id"`
	SourceID          int64    `json:"source_id"`
	Provider          string   `json:"provider"`
	Account           string   `json:"account"`
	ProviderMessageID string   `json:"provider_message_id,omitempty"`
	ChatID            string   `json:"chat_id,omitempty"`
	Mailbox           string   `json:"mailbox,omitempty"`
	UIDValidity       uint32   `json:"uidvalidity,omitzero" format:"int64" maximum:"4294967295"`
	UID               uint32   `json:"uid,omitzero" format:"int64" maximum:"4294967295"`
	Kind              string   `json:"kind"`
	Add               []string `json:"add,omitempty"`
	Remove            []string `json:"remove,omitempty"`
	Archived          *bool    `json:"archived,omitempty"`
}

type Receipt struct {
	Action

	Actor     string `json:"actor"`
	Status    string `json:"status"`
	LastError string `json:"last_error,omitempty"`
	Attempts  int    `json:"attempts"`
	CreatedAt int64  `json:"created_at_us"`
	UpdatedAt int64  `json:"updated_at_us"`
}

type ActionQuery struct {
	MessageID     int64
	Key           string
	Failed        bool
	Limit, Offset int
}

type ActionList struct {
	Actions []Receipt `json:"actions"`
}

func ActionKey(key string) (string, error) {
	if key == "" {
		return rand.Text(), nil
	}
	if err := ValidateActionKey(key); err != nil {
		return "", err
	}
	return strings.TrimSpace(key), nil
}

// ValidateActionKey checks an explicitly supplied key before omission can erase it.
func ValidateActionKey(key string) error {
	key = strings.TrimSpace(key)
	if key == "" || len(key) > 128 || strings.ContainsRune(key, 0) {
		return Failure("invalid_request", "action_key must contain 1–128 bytes", nil, nil)
	}
	return nil
}

// SameStep compares normalized sets using the provider's equality rules.
func (a Action) SameStep(b Action) bool {
	if a.Key != b.Key || a.MessageID != b.MessageID || a.SourceID != b.SourceID || a.Provider != b.Provider || a.Account != b.Account || a.ProviderMessageID != b.ProviderMessageID || a.ChatID != b.ChatID || a.Mailbox != b.Mailbox || a.UIDValidity != b.UIDValidity || a.UID != b.UID || a.Kind != b.Kind {
		return false
	}
	if a.Archived != nil || b.Archived != nil {
		return a.Archived != nil && b.Archived != nil && *a.Archived == *b.Archived
	}
	same := func(x, y []string) bool {
		return len(x) == len(y) && Verify(y, MessageTagChange{Add: x}, a.Provider != "gmail")
	}
	return same(a.Add, b.Add) && same(a.Remove, b.Remove)
}
