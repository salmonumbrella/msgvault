package githubsync

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textutil"
)

// ReplyTarget describes where a reply would go according to the archive.
type ReplyTarget struct {
	AccountID    int64
	RepoID       int64
	Number       int
	DiscussionID string
	MessageKey   string
	Destination  string
}

// ResolveReplyTarget checks local evidence only. GitHub may have changed since sync.
func ResolveReplyTarget(ctx context.Context, st *store.Store, messageID int64) (ReplyTarget, error) {
	rows, err := st.GetArchivedMessagesSummariesByIDsContext(ctx, []int64{messageID})
	if err != nil {
		return ReplyTarget{}, err
	}
	if len(rows) == 0 {
		return ReplyTarget{}, fmt.Errorf("message %d: %w", messageID, store.ErrMessageNotFound)
	}
	msg := rows[0]
	source, err := st.GetSourceByIDContext(ctx, msg.SourceID)
	if err != nil {
		return ReplyTarget{}, err
	}
	account, err := strconv.ParseInt(source.Identifier, 10, 64)
	if source.SourceType != SourceType || source.MergedIntoSourceID != 0 || err != nil || account <= 0 || strconv.FormatInt(account, 10) != source.Identifier {
		return ReplyTarget{}, errors.New("message has no valid archived GitHub account")
	}
	switch msg.MessageType {
	case "github_review":
		return ReplyTarget{}, errors.New("a review summary cannot receive an inline reply")
	case "github_event":
		return ReplyTarget{}, errors.New("a GitHub activity event cannot receive a reply")
	}
	saved, err := st.GetMessageMetadataContext(ctx, messageID)
	if err != nil {
		return ReplyTarget{}, err
	}
	var metadata struct {
		Platform     string `json:"platform"`
		Account      string `json:"source_identifier"`
		Message      string `json:"external_message_id"`
		Conversation string `json:"external_conversation_id"`
		Provider     struct {
			GitHub replyEvidence `json:"github"`
		} `json:"provider_metadata"`
	}
	if !saved.Valid || json.Unmarshal([]byte(saved.String), &metadata) != nil ||
		metadata.Platform != SourceType || metadata.Account != source.Identifier ||
		metadata.Message != msg.SourceMessageID || metadata.Conversation != msg.SourceConversationID {
		return ReplyTarget{}, errors.New("missing or inconsistent GitHub message metadata")
	}
	thread, err := parseThreadKey(metadata.Conversation)
	if err != nil || thread.key() != metadata.Conversation ||
		(!thread.Discussion && (thread.RepoID <= 0 || thread.Number <= 0)) ||
		(thread.Discussion && !validNodeID(thread.NodeID)) {
		return ReplyTarget{}, errors.New("invalid archived GitHub thread key")
	}
	savedThread, err := st.GetConversationMetadataContext(ctx, msg.ConversationID)
	if err != nil {
		return ReplyTarget{}, err
	}
	if !decodeReplyThread(savedThread, &thread) {
		return ReplyTarget{}, errors.New("invalid archived GitHub thread metadata")
	}
	// After the polling window, Unfollowed alone cannot distinguish expiry from lost access.
	if thread.Unfollowed && !thread.pastFollowWindow() {
		return ReplyTarget{}, errors.New("GitHub reported this thread deleted or inaccessible")
	}
	destination, err := metadata.Provider.GitHub.destination(thread, msg.MessageType, metadata.Message)
	if err != nil {
		return ReplyTarget{}, err
	}
	target := ReplyTarget{AccountID: account, MessageKey: metadata.Message, Destination: destination}
	if thread.Discussion {
		target.DiscussionID = thread.NodeID
	} else {
		target.RepoID, target.Number = thread.RepoID, thread.Number
	}
	return target, nil
}

// Sync can recover null state by rediscovering the thread. Lookup only
// has the archived evidence, so it must understand every saved version.
func decodeReplyThread(raw sql.NullString, thread *threadState) bool {
	obj, err := threadMetadata(raw)
	if err != nil || (raw.Valid && raw.String != "" && obj == nil) {
		return false
	}
	for key := range obj {
		if strings.HasPrefix(key, "github_v") && key != "github_v1" {
			return false
		}
	}
	value, ok := obj["github_v1"]
	return !ok || (value.Kind() == '{' && json.Unmarshal(value, thread) == nil)
}

func validNodeID(id string) bool {
	return strings.TrimSpace(id) != "" && !strings.Contains(id, "#") && textutil.SanitizeTerminal(id) == id
}

// Keep presence distinct from null, especially for in_reply_to_id.
type replyEvidence struct {
	IssueURL jsontext.Value `json:"issue_url"`
	PullURL  jsontext.Value `json:"pull_request_url"`
	ID       jsontext.Value `json:"id"`
	Number   jsontext.Value `json:"number"`
	Event    jsontext.Value `json:"event"`
	Parent   jsontext.Value `json:"in_reply_to_id"`
	Replies  jsontext.Value `json:"replies"`
	ReviewID jsontext.Value `json:"pull_request_review_id"`
	Path     jsontext.Value `json:"path"`
}

func matchesParentURL(raw jsontext.Value, resource string, number int) bool {
	if raw == nil {
		return true
	}
	var link string
	if json.Unmarshal(raw, &link) != nil {
		return false
	}
	u, err := url.Parse(link)
	return err == nil && strings.HasSuffix(u.Path, "/"+resource+"/"+strconv.Itoa(number))
}

func validRepliesConnection(raw jsontext.Value) bool {
	var replies struct {
		Nodes    []gqlPost `json:"nodes"`
		PageInfo struct {
			HasNextPage *bool          `json:"hasNextPage"`
			EndCursor   jsontext.Value `json:"endCursor"`
		} `json:"pageInfo"`
	}
	if json.Unmarshal(raw, &replies) != nil || replies.Nodes == nil || replies.PageInfo.HasNextPage == nil {
		return false
	}
	for _, node := range replies.Nodes {
		if !validNodeID(node.ID) {
			return false
		}
	}
	cursor := replies.PageInfo.EndCursor.Kind()
	return cursor == '"' || (cursor == 'n' && !*replies.PageInfo.HasNextPage)
}

func (e replyEvidence) destination(thread threadState, kind, key string) (string, error) {
	prefix, suffix, _ := strings.Cut(key, ":")
	invalid := errors.New("GitHub message does not establish a supported reply target")
	if e.Parent != nil {
		return "", errors.New("cannot target an inline review reply")
	}
	inline := e.ReviewID != nil || e.Path != nil
	if thread.Discussion {
		var node string
		if json.Unmarshal(e.ID, &node) != nil || !validNodeID(node) || node != suffix ||
			inline || e.Event != nil || e.Number != nil || e.IssueURL != nil || e.PullURL != nil {
			return "", invalid
		}
		switch {
		case prefix == "discussion" && kind == "github_thread" && node == thread.NodeID && e.Replies == nil:
			return "top-level Discussion comment", nil
		case prefix == "discussion_comment" && kind == "github_comment" && node != thread.NodeID:
			// Only top-level comments retain the replies connection. Flattened
			// replies, including those from later pages, have no parent evidence.
			if !validRepliesConnection(e.Replies) {
				return "", errors.New("cannot establish a top-level Discussion comment")
			}
			return "reply to Discussion comment " + node, nil
		}
		return "", invalid
	}
	if !matchesParentURL(e.IssueURL, "issues", thread.Number) || !matchesParentURL(e.PullURL, "pulls", thread.Number) {
		return "", invalid
	}
	var id int64
	if json.Unmarshal(e.ID, &id) != nil || id <= 0 || strconv.FormatInt(id, 10) != suffix || e.Replies != nil {
		return "", invalid
	}
	switch {
	case prefix == "issue" && kind == "github_thread" && !inline && e.Event == nil:
		var number int
		if json.Unmarshal(e.Number, &number) == nil && number == thread.Number {
			return "top-level timeline comment", nil
		}
	case prefix == "comment" && kind == "github_comment" && !inline && e.Number == nil:
		var event string
		if json.Unmarshal(e.Event, &event) == nil && event == "commented" {
			return "top-level timeline comment", nil
		}
	case prefix == "review_comment" && kind == "github_comment" && e.Event == nil && e.Number == nil:
		if !thread.CheckedAt.IsZero() && !thread.PullRequest {
			return "", invalid
		}
		var reviewID int64
		var path string
		if inline && (e.ReviewID == nil || json.Unmarshal(e.ReviewID, &reviewID) == nil && reviewID > 0) &&
			(e.Path == nil || json.Unmarshal(e.Path, &path) == nil && path != "") {
			return "reply to inline review comment " + suffix, nil
		}
	}
	return "", invalid
}
