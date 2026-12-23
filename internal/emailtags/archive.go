package emailtags

// ArchiveChange requires an explicit desired state, including false for unarchive.
type ArchiveChange struct {
	ActionKey string `json:"action_key,omitempty" maxLength:"128"`
	Archived  *bool  `json:"archived" nullable:"false"`
	DryRun    bool   `json:"dry_run,omitempty"`
	WholeChat bool   `json:"whole_chat,omitempty"`
}

// ArchiveResult describes the verified provider state or the dry-run projection.
type ArchiveResult struct {
	Receipt   *Receipt `json:"receipt,omitempty"`
	ChatID    string   `json:"chat_id,omitempty"`
	MessageID int64    `json:"message_id"`
	SourceID  int64    `json:"source_id"`
	Archived  bool     `json:"archived"`
	Changed   bool     `json:"changed"`
	DryRun    bool     `json:"dry_run"`
	Verified  bool     `json:"verified"`
}
