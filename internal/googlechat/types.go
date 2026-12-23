// Package googlechat imports explicitly supplied, extracted Google Chat Takeout parts.
package googlechat

import (
	"net/url"
	"regexp"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/apiimport"
)

const SourceType = "google_chat"

// ImportOptions never defaults to a provider account or a user data directory.
type ImportOptions struct {
	Me             string
	Roots          []string
	AttachmentsDir string
}

type ImportSummary struct {
	SourceID                                                                            int64
	Duration                                                                            time.Duration
	Conversations, MembershipWithoutMessages, MessagesSupplied                          int
	Duplicates, Unsupported, DatesUnparsed, UnknownSenders, UnknownMembers              int
	AttachmentsStored, AttachmentsMissing, AttachmentsUnsupported, AttachmentsOversized int
	MessagesAdded                                                                       int64
}

type person struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

type message struct {
	ID          string         `json:"message_id"`
	Topic       string         `json:"topic_id"`
	Creator     person         `json:"creator"`
	Created     string         `json:"created_date"`
	Text        string         `json:"text"`
	Annotations []annotation   `json:"annotations"`
	Files       []attachedFile `json:"attached_files"`
}

type annotation struct {
	Drive struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"drive_metadata"`
}

const driveLinkPrefix = "https://drive.google.com/open?id="

var driveLink = regexp.MustCompile(regexp.QuoteMeta(driveLinkPrefix) + `[a-zA-Z0-9_-]+`)

func (m *message) bodyText() string {
	if len(m.Annotations) == 0 {
		return m.Text
	}
	seen := make(map[string]bool)
	for _, link := range driveLink.FindAllString(m.Text, -1) {
		seen[link] = true
	}
	var body strings.Builder
	body.WriteString(m.Text)
	separator := "\n"
	if m.Text == "" || strings.HasSuffix(m.Text, "\n") {
		separator = ""
	}
	for _, a := range m.Annotations {
		id := strings.TrimSpace(a.Drive.ID)
		if id == "" {
			continue
		}
		link := driveLinkPrefix + url.QueryEscape(id)
		if seen[link] {
			continue
		}
		seen[link] = true
		body.WriteString(separator)
		separator = "\n"
		if title := strings.TrimSpace(a.Drive.Title); title != "" {
			body.WriteString(title)
			body.WriteByte(' ')
		}
		body.WriteString(link)
	}
	return body.String()
}

type attachedFile struct {
	Original string `json:"original_name"`
	Export   string `json:"export_name"`
}

type groupInfo struct {
	Name    string   `json:"name"`
	Members []person `json:"members"`
}

type userInfo struct {
	User        person `json:"user"`
	Memberships []struct {
		Group string `json:"group_id"`
		State string `json:"membership_state"`
	} `json:"membership_info"`
}

// NormalizeOwner validates a bare account email for both CLI and package callers.
func NormalizeOwner(value string) (string, error) {
	return apiimport.NormalizeEmail("googlechat: --me", value)
}

func parseDate(value string) time.Time {
	value = strings.ReplaceAll(strings.ReplaceAll(value, "\u202f", " "), "\u00a0", " ")
	// Only English UTC dates are interpreted. Other zone
	// names have no trustworthy offset and remain available in the raw record.
	if !strings.HasSuffix(value, " UTC") {
		return time.Time{}
	}
	for _, layout := range []string{
		"Monday, January 2, 2006 at 3:04:05 PM MST",
		"Monday, 2 January 2006 at 15:04:05 MST",
	} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
}
