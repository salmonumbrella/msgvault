package emailtags

type ReadChange struct {
	Read   *bool `json:"read" nullable:"false"`
	All    bool  `json:"all,omitempty"`
	DryRun bool  `json:"dry_run,omitempty"`
}

type ReadState struct {
	Read        bool `json:"read"`
	UnreadCount int  `json:"unread_count"`
}

type ReadResult struct {
	MessageID int64      `json:"message_id"`
	SourceID  int64      `json:"source_id"`
	ChatID    string     `json:"chat_id"`
	Before    ReadState  `json:"before"`
	After     *ReadState `json:"after,omitempty"`
	Changed   bool       `json:"changed"`
	DryRun    bool       `json:"dry_run"`
	Verified  bool       `json:"verified"`
}
