package reddit

import (
	"go.kenn.io/msgvault/internal/messageimport"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var fullname = regexp.MustCompile(`^t3_[a-z0-9]+$`)

type listing struct {
	Kind string `json:"kind"`
	Data struct {
		After    string `json:"after"`
		Children []struct {
			Kind string        `json:"kind"`
			Data subredditPost `json:"data"`
		} `json:"children"`
	} `json:"data"`
}
type subredditPost struct {
	Name      string  `json:"name"`
	Subreddit string  `json:"subreddit"`
	Title     string  `json:"title"`
	Selftext  string  `json:"selftext"`
	Created   float64 `json:"created_utc"`
	Permalink string  `json:"permalink"`
	URL       string  `json:"url"`
	IsSelf    bool    `json:"is_self"`
	Removed   string  `json:"removed_by_category"`
}

func (p subredditPost) removed() bool {
	return p.Removed != "" || p.Selftext == "[removed]" || p.Selftext == "[deleted]"
}

// message keeps a link post's target in its metadata and in the body, after
// any selftext, so search finds it.
func (p subredditPost) message(name string) messageimport.ImportedMessage {
	body := p.Selftext
	metadata := map[string]any{}
	if u, err := url.Parse(p.URL); !p.IsSelf && err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
		metadata["outbound_url"] = p.URL
		if strings.TrimSpace(body) != "" {
			body += "\n\n"
		}
		body += p.URL
	}
	permalink := ""
	if strings.HasPrefix(p.Permalink, "/r/") {
		permalink = "https://www.reddit.com" + p.Permalink
	}
	return messageimport.ImportedMessage{
		ExternalID: p.Name, MessageType: MessageType,
		Conversation: messageimport.MessageImportConversation{ExternalID: name, Title: name},
		Sender:       messageimport.MessageImportSender{Name: name, ID: name},
		Title:        p.Title, BodyMarkdown: body, SentAt: time.Unix(int64(p.Created), 0).UTC().Format(time.RFC3339),
		URL: permalink, Metadata: metadata,
	}
}
