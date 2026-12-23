package reddit

import (
	"errors"
	"net/url"
	"strings"
	"time"

	api "github.com/vartanbeno/go-reddit/v2/reddit"
	"go.kenn.io/msgvault/internal/messageimport"
)

// go-reddit omits the removal category from its Post.
type post struct {
	api.Post

	RemovedByCategory string `json:"removed_by_category"`
	Removed           bool   `json:"removed"`
}

func (p post) removed() bool {
	body := strings.TrimSpace(p.Body)
	return p.Removed || p.RemovedByCategory != "" || body == "[removed]" || body == "[deleted]" || p.Title == "[removed]" || p.Title == "[deleted]"
}

func (p post) message(name string) (messageimport.ImportedMessage, error) {
	if p.Created == nil || p.Created.Unix() <= 0 || !strings.HasPrefix(strings.ToLower(p.Permalink), "/"+name+"/comments/"+p.ID+"/") {
		return messageimport.ImportedMessage{}, errors.New("invalid Reddit timestamp or permalink")
	}
	m := messageimport.ImportedMessage{
		ExternalID: p.FullID, MessageType: "reddit_post",
		Conversation: messageimport.MessageImportConversation{ExternalID: name, Title: name},
		Sender:       messageimport.MessageImportSender{Name: name, ID: name},
		Title:        p.Title,
		BodyMarkdown: p.Body,
		SentAt:       p.Created.UTC().Format(time.RFC3339),
		URL:          "https://www.reddit.com" + p.Permalink,
	}
	if u, err := url.Parse(p.URL); err == nil && !p.IsSelfPost && u.Hostname() != "" && u.User == nil && (u.Scheme == "https" || u.Scheme == "http") {
		if m.BodyMarkdown != "" {
			m.BodyMarkdown += "\n\n"
		}
		m.BodyMarkdown += u.String()
	}
	return m, nil
}
