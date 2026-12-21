package githubsync

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"go.kenn.io/msgvault/internal/messageimport"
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
	var metadata messageimport.Metadata[struct {
		GitHub replyEvidence `json:"github"`
	}]
	if !saved.Valid || json.Unmarshal([]byte(saved.String), &metadata) != nil ||
		metadata.Platform != SourceType || metadata.SourceIdentifier != source.Identifier ||
		metadata.ExternalMessageID != msg.SourceMessageID || metadata.ExternalConversationID != msg.SourceConversationID {
		return ReplyTarget{}, errors.New("missing or inconsistent GitHub message metadata")
	}
	thread, err := parseThreadKey(msg.SourceConversationID)
	if err != nil || thread.key() != msg.SourceConversationID ||
		(!thread.Discussion && (thread.RepoID <= 0 || thread.Number <= 0)) ||
		(thread.Discussion && !validNodeID(thread.NodeID)) {
		return ReplyTarget{}, errors.New("invalid archived GitHub thread key")
	}
	savedThread, err := st.GetConversationMetadataContext(ctx, msg.ConversationID)
	if err != nil {
		return ReplyTarget{}, err
	}
	if !decodeThreadMetadata(savedThread, &thread, true) {
		return ReplyTarget{}, errors.New("invalid archived GitHub thread metadata")
	}
	// After the polling window, Unfollowed alone cannot distinguish expiry from lost access.
	if thread.Unfollowed && (thread.Discussion || !thread.pastFollowWindow()) {
		return ReplyTarget{}, errors.New("GitHub reported this thread deleted or inaccessible")
	}
	destination, err := metadata.ProviderMetadata.GitHub.destination(thread, msg.MessageType, msg.SourceMessageID, msg.Subject)
	if err != nil {
		return ReplyTarget{}, err
	}
	target := ReplyTarget{AccountID: account, MessageKey: msg.SourceMessageID, Destination: destination}
	if thread.Discussion {
		target.DiscussionID = thread.NodeID
	} else {
		target.RepoID, target.Number = thread.RepoID, thread.Number
	}
	return target, nil
}

func validNodeID(id string) bool {
	return id != "" && !strings.ContainsFunc(id, unicode.IsSpace) && !strings.Contains(id, "#") && textutil.SanitizeTerminal(id) == id
}

// Keep presence distinct from null, especially for in_reply_to_id.
type replyEvidence struct {
	PullRequest *struct {
		URL jsontext.Value `json:"url"`
	} `json:"pull_request"`
	URL      jsontext.Value `json:"url"`
	RepoURL  jsontext.Value `json:"repository_url"`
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

var archivedRepoPrefix = regexp.MustCompile(`^([a-zA-Z0-9_-]+/[a-zA-Z0-9_.-]+)#([1-9][0-9]*)( |$)`)

func (e replyEvidence) matchesURLs(prefix, id, subject string, thread threadState) bool {
	// Compare only the subject saved with this message. The conversation
	// title may reflect a later repository rename.
	var name string
	if match := archivedRepoPrefix.FindStringSubmatch(subject); match != nil {
		if match[2] != strconv.Itoa(thread.Number) {
			return false
		}
		name = match[1]
	}
	number := strconv.Itoa(thread.Number)
	issue, pull := "/issues/"+number, "/pulls/"+number
	switch prefix {
	case "issue":
		// A PR opening can carry the issue API URL or its pull request URL.
		return e.IssueURL == nil && e.PullURL == nil &&
			(matchesRepoURL(e.URL, issue, thread, name) ||
				e.PullRequest != nil && matchesRepoURL(e.URL, pull, thread, name)) &&
			(e.PullRequest == nil || matchesRepoURL(e.PullRequest.URL, pull, thread, name)) &&
			matchesRepoURL(e.RepoURL, "", thread, name)
	case "comment":
		return e.RepoURL == nil && e.PullRequest == nil && e.PullURL == nil &&
			matchesRepoURL(e.URL, "/issues/comments/"+id, thread, name) &&
			matchesRepoURL(e.IssueURL, issue, thread, name)
	case "review_comment":
		return e.RepoURL == nil && e.PullRequest == nil && e.IssueURL == nil &&
			matchesRepoURL(e.URL, "/pulls/comments/"+id, thread, name) &&
			matchesRepoURL(e.PullURL, pull, thread, name)
	}
	return false
}

func matchesRepoURL(raw jsontext.Value, suffix string, thread threadState, name string) bool {
	if raw == nil {
		return true
	}
	var link string
	if json.Unmarshal(raw, &link) != nil {
		return false
	}
	u, err := url.Parse(link)
	if err != nil {
		return false
	}
	repo, ok := strings.CutSuffix(u.Path, suffix)
	if !ok {
		return false
	}
	parts := strings.Split(repo, "/")
	n := len(parts)
	if n >= 3 && parts[n-3] == "repos" {
		return strings.EqualFold(name, parts[n-2]+"/"+parts[n-1])
	}
	return n >= 2 && parts[n-2] == "repositories" && parts[n-1] == strconv.FormatInt(thread.RepoID, 10)
}

func validRepliesConnection(raw jsontext.Value) bool {
	var replies struct {
		Nodes    jsontext.Value `json:"nodes"`
		PageInfo jsontext.Value `json:"pageInfo"`
	}
	return json.Unmarshal(raw, &replies) == nil && replies.Nodes.Kind() == '[' && replies.PageInfo.Kind() == '{'
}

func (e replyEvidence) destination(thread threadState, kind, key, subject string) (string, error) {
	prefix, suffix, _ := strings.Cut(key, ":")
	invalid := errors.New("GitHub message does not establish a supported reply target")
	if e.Parent != nil {
		return "", errors.New("cannot target an inline review reply")
	}
	inline := e.ReviewID != nil || e.Path != nil
	if thread.Discussion {
		var node string
		if json.Unmarshal(e.ID, &node) != nil || !validNodeID(node) || node != suffix ||
			inline || e.Event != nil || e.Number != nil || e.PullRequest != nil || e.RepoURL != nil || e.IssueURL != nil || e.PullURL != nil {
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
	var id int64
	if json.Unmarshal(e.ID, &id) != nil || id <= 0 || strconv.FormatInt(id, 10) != suffix ||
		e.Replies != nil || !e.matchesURLs(prefix, suffix, subject, thread) {
		return "", invalid
	}
	switch {
	case prefix == "issue" && kind == "github_thread" && !inline && e.Event == nil:
		if !thread.CheckedAt.IsZero() && thread.PullRequest != (e.PullRequest != nil) {
			return "", invalid
		}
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
		if json.Unmarshal(e.ReviewID, &reviewID) == nil && reviewID > 0 &&
			(e.Path == nil || json.Unmarshal(e.Path, &path) == nil && path != "") {
			return "reply to inline review comment " + suffix, nil
		}
	}
	return "", invalid
}
