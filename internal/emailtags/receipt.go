package emailtags

import "time"

const (
	MaxActionKeyBytes = 128
	StatusPending     = "pending"
	StatusApplied     = "applied"
	StatusFailed      = "failed"
	StatusUnknown     = "unknown"
	KindEmailTags     = "email_tags"
	KindGmailArchive  = "gmail_archive"
)

// Receipt records the public, non-sensitive state of a provider action.
type Receipt struct {
	ActionKey string    `json:"action_key"`
	Kind      string    `json:"kind"`
	Status    string    `json:"status"`
	Attempts  int       `json:"attempts"`
	LastError string    `json:"last_error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ValidateActionKey rejects keys that cannot be safely passed between clients.
func ValidateActionKey(key string) error {
	if len(key) == 0 || len(key) > MaxActionKeyBytes {
		return Failure("invalid_request", "action_key must contain 1 to 128 printable ASCII characters", nil, nil)
	}
	for _, b := range []byte(key) {
		if b < 0x21 || b > 0x7e {
			return Failure("invalid_request", "action_key must contain 1 to 128 printable ASCII characters", nil, nil)
		}
	}
	return nil
}

func FoldsCase(provider string) bool { return provider == "imap" || provider == "msmail" }
