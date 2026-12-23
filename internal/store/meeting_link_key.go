package store

import (
	"encoding/json/v2"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/meetingcontent"
)

// meetingLinkKey is a tuple so provider identifiers cannot collide through separators.
type meetingLinkKey [4]string

func canonicalMeetingKey(kind, namespace, value string, at *time.Time) meetingLinkKey {
	key := meetingLinkKey{kind, strings.ToLower(strings.TrimSpace(namespace)), value, ""}
	if at != nil {
		key[3] = at.UTC().Format(time.RFC3339Nano)
	}
	return key
}

func (k meetingLinkKey) text() string {
	value, _ := json.Marshal(k)
	return string(value)
}

// PostgreSQL B-tree entries on 8 KiB pages allow 2704 bytes including
// the index tuple (8 bytes) and text header (4 bytes). The JSON key is
// always larger than the event URL, so check it for both projections.
func teamsJoinKey(url string) meetingLinkKey {
	const maxKeyBytes = 2704 - 8 - 4
	if url != "" && len(url) <= maxKeyBytes {
		key := canonicalMeetingKey("teams_join_url", "", url, nil)
		if len(key.text()) <= maxKeyBytes {
			return key
		}
	}
	return meetingLinkKey{}
}

func deriveMeetingLinkKey(content meetingcontent.Content) meetingLinkKey {
	evidence := content.LinkEvidence
	if evidence.GoogleEventID != "" && strings.TrimSpace(evidence.CalendarOwner) != "" {
		return canonicalMeetingKey("google_event_id", evidence.CalendarOwner, evidence.GoogleEventID, nil)
	}
	if evidence.ICalUID != "" && evidence.ScheduledAt != nil {
		return canonicalMeetingKey("ical_uid", "", evidence.ICalUID, evidence.ScheduledAt)
	}
	return teamsJoinKey(evidence.TeamsJoinURL)
}
