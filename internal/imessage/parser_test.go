package imessage

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAppleTimestampToTime(t *testing.T) {
	tests := []struct {
		name     string
		ts       int64
		wantYear int
		wantZero bool
	}{
		{
			name:     "zero returns zero time",
			ts:       0,
			wantZero: true,
		},
		{
			name:     "nanoseconds - 2024-01-01",
			ts:       725760000000000000, // 2024-01-01 00:00:00 UTC in Apple nanoseconds
			wantYear: 2024,
		},
		{
			name:     "seconds - 2024-01-01",
			ts:       725760000, // 2024-01-01 00:00:00 UTC in Apple seconds
			wantYear: 2024,
		},
		{
			name:     "nanoseconds - 2020-06-15",
			ts:       613872000000000000, // 2020-06-15 in Apple nanoseconds
			wantYear: 2020,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := appleTimestampToTime(tt.ts)
			if tt.wantZero {
				assert.True(t, got.IsZero(), "expected zero time, got %v", got)
				return
			}
			assert.Equal(t, tt.wantYear, got.Year(), "year (time: %v)", got)
		})
	}
}

// Rejecting sentinels and calendar overflow protects archive and cache dates.
func TestAppleTimestampToTimeArchiveDates(t *testing.T) {
	tests := []struct {
		name string
		ts   int64
		want string // empty means no date
	}{
		{"minimum sentinel", math.MinInt64, ""},
		{"maximum sentinel", math.MaxInt64, ""},
		{"minimum adjacent nanoseconds", math.MinInt64 + 1, "1708-09-22T00:12:43.145224193Z"},
		{"maximum adjacent nanoseconds", math.MaxInt64 - 1, "2293-04-11T23:47:16.854775806Z"},
		{"zero", 0, ""},
		{"negative seconds", -1, "2000-12-31T23:59:59Z"},
		{"negative nanosecond fraction", -978307200123456789, "1969-12-31T23:59:59.876543211Z"},
		{"positive nanosecond fraction", 725760000123456789, "2024-01-01T00:00:00.123456789Z"},
		{"positive seconds threshold", 1000000000000, ""},
		{"positive nanoseconds threshold", 1000000000001, "2001-01-01T00:16:40.000000001Z"},
		{"negative seconds threshold", -1000000000000, ""},
		{"negative nanoseconds threshold", -1000000000001, "2000-12-31T23:43:19.999999999Z"},
		{"Go zero instant", -63113904000, ""},
		{"first nonzero supported second", -63113903999, "0001-01-01T00:00:01Z"},
		{"before supported calendar", -63113904001, ""},
		{"last supported second", 252423993599, "9999-12-31T23:59:59Z"},
		{"after supported calendar", 252423993600, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := appleTimestampToTime(tt.ts)
			if tt.want == "" {
				assert.True(t, got.IsZero(), "got %v", got)
				return
			}
			want, err := time.Parse(time.RFC3339Nano, tt.want)
			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
}

// Every nonzero conversion must fit the archive's calendar and JSON dates.
func FuzzAppleTimestampToTimeArchiveRange(f *testing.F) {
	for _, ts := range []int64{math.MinInt64, math.MaxInt64, 0, -63113904001, 252423993600, -978307200123456789, math.MinInt64 + 1, math.MaxInt64 - 1} {
		f.Add(ts)
	}
	f.Fuzz(func(t *testing.T, ts int64) {
		got := appleTimestampToTime(ts)
		if ts == math.MinInt64 || ts == math.MaxInt64 || ts == 0 {
			assert.True(t, got.IsZero(), "sentinel %d became %v", ts, got)
		} else if !got.IsZero() {
			assert.GreaterOrEqual(t, got.Year(), 1)
			assert.LessOrEqual(t, got.Year(), 9999)
			_, err := got.MarshalJSON()
			assert.NoError(t, err, "timestamp %d became %v", ts, got)
		}
	})
}

func TestTimeToAppleTimestamp(t *testing.T) {
	// 2024-01-01 00:00:00 UTC
	tm := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	// In seconds
	gotSec := timeToAppleTimestamp(tm, false)
	assert.Equal(t, int64(725760000), gotSec, "seconds")

	// In nanoseconds
	gotNano := timeToAppleTimestamp(tm, true)
	assert.Equal(t, int64(725760000000000000), gotNano, "nanoseconds")
	assert.Equal(t, int64(math.MaxInt64), timeToAppleTimestamp(time.Date(2400, 1, 1, 0, 0, 0, 0, time.UTC), true))
	assert.Equal(t, int64(math.MinInt64), timeToAppleTimestamp(time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC), true))
}

func TestRoundTripTimestamp(t *testing.T) {
	original := time.Date(2024, 6, 15, 12, 30, 45, 0, time.UTC)

	// Round trip through nanoseconds
	appleNano := timeToAppleTimestamp(original, true)
	recovered := appleTimestampToTime(appleNano)
	assert.True(t, recovered.Equal(original), "nanosecond round trip: got %v, want %v", recovered, original)

	// Round trip through seconds (loses sub-second precision)
	appleSec := timeToAppleTimestamp(original, false)
	recoveredSec := appleTimestampToTime(appleSec)
	expected := time.Date(2024, 6, 15, 12, 30, 45, 0, time.UTC)
	assert.True(t, recoveredSec.Equal(expected), "second round trip: got %v, want %v", recoveredSec, expected)
}

func TestResolveHandle(t *testing.T) {
	tests := []struct {
		name            string
		handleID        string
		wantPhone       string
		wantEmail       string
		wantDisplayName string
	}{
		{
			name:      "email address",
			handleID:  "John@Example.com",
			wantEmail: "john@example.com",
		},
		{
			name:      "US phone with +1",
			handleID:  "+15551234567",
			wantPhone: "+15551234567",
		},
		{
			name:      "US phone 10 digits",
			handleID:  "5551234567",
			wantPhone: "+15551234567",
		},
		{
			name:      "US phone with formatting",
			handleID:  "(555) 123-4567",
			wantPhone: "+15551234567",
		},
		{
			name:      "US phone 11 digits with 1",
			handleID:  "15551234567",
			wantPhone: "+15551234567",
		},
		{
			name:      "international phone",
			handleID:  "+447911123456",
			wantPhone: "+447911123456",
		},
		{
			name: "empty string",
		},
		{
			name:            "short code (not a phone)",
			handleID:        "12345",
			wantDisplayName: "12345",
		},
		{
			name:            "handle with prefix falls to raw handle",
			handleID:        "p:+1555123",
			wantPhone:       "",
			wantDisplayName: "p:+1555123",
		},
		{
			name:            "system handle without digits",
			handleID:        "system",
			wantDisplayName: "system",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotPhone, gotEmail, gotDisplay := resolveHandle(tt.handleID)
			assert.Equal(t, tt.wantPhone, gotPhone, "phone")
			assert.Equal(t, tt.wantEmail, gotEmail, "email")
			assert.Equal(t, tt.wantDisplayName, gotDisplay, "displayName")
		})
	}
}

func TestSnippet(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		maxLen int
		want   string
	}{
		{"short text", "hello", 100, "hello"},
		{"long text", "hello world this is a long message", 10, "hello worl"},
		{"empty", "", 100, ""},
		{"multiline", "line1\nline2\nline3", 100, "line1 line2 line3"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := snippet(tt.input, tt.maxLen)
			assert.Equal(t, tt.want, got)
		})
	}
}
