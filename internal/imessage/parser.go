package imessage

import (
	"math"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/textimport"
	"go.kenn.io/msgvault/internal/textutil"
)

// appleEpochOffset is the number of seconds between Unix epoch (1970-01-01)
// and Apple/Core Data epoch (2001-01-01).
const appleEpochOffset int64 = 978307200
const appleNanosecondThreshold int64 = 1_000_000_000_000
const appleMinSeconds int64 = -63_113_904_000
const appleMaxSeconds int64 = 252_423_993_599

// appleTimestampToTime converts an Apple epoch timestamp to time.Time.
// macOS High Sierra+ stores dates as nanoseconds since Apple epoch;
// older versions use seconds. We detect the format by checking magnitude.
// Sentinel values and dates outside years 1 through 9999 have no date.
func appleTimestampToTime(ts int64) time.Time {
	if ts == 0 || ts == math.MinInt64 || ts == math.MaxInt64 {
		return time.Time{}
	}
	// Values > 1e12 are nanoseconds (1e12 ns = ~16 minutes from epoch,
	// while 1e12 seconds from epoch = year ~33700).
	sec, nsec := ts, int64(0)
	if ts > appleNanosecondThreshold || ts < -appleNanosecondThreshold {
		sec = ts / 1_000_000_000
		nsec = ts % 1_000_000_000
	}
	// Apple seconds for 0001-01-01 and 9999-12-31 23:59:59 UTC.
	// Check before adding the epoch offset so invalid values cannot overflow.
	if sec < appleMinSeconds || sec > appleMaxSeconds {
		return time.Time{}
	}
	return time.Unix(sec+appleEpochOffset, nsec).UTC()
}

// timeToAppleTimestamp converts a time.Time to an Apple epoch timestamp.
// If useNano is true, returns nanoseconds; otherwise returns seconds.
func timeToAppleTimestamp(t time.Time, useNano bool) int64 {
	appleSec := t.Unix() - appleEpochOffset
	if useNano {
		return t.Sub(time.Unix(appleEpochOffset, 0)).Nanoseconds()
	}
	return appleSec
}

// resolveHandle classifies an iMessage handle ID as a phone number,
// email address, or raw identifier (e.g. system handles).
//
// displayName is only set for non-phone, non-email handles (e.g. Apple
// system identifiers). chat.db carries no contact names — UI layers
// fall back to phone/email when display_name is empty.
func resolveHandle(handleID string) (phone, email, displayName string) {
	if handleID == "" {
		return "", "", ""
	}
	normalized, err := textimport.NormalizePhone(handleID)
	if err == nil {
		return normalized, "", ""
	}
	if strings.Contains(handleID, "@") {
		return "", strings.ToLower(handleID), ""
	}
	return "", "", handleID
}

// snippet returns the first n characters of s, suitable for message preview.
func snippet(s string, maxLen int) string {
	return textutil.PrefixRunes(strings.Join(strings.Fields(s), " "), maxLen)
}
