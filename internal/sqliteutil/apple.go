package sqliteutil

import (
	"math"
	"time"
)

// AppleTime converts Core Data seconds since 2001-01-01 UTC.
func AppleTime(value float64) time.Time {
	seconds := math.Floor(value)
	return time.Unix(int64(seconds)+978307200, int64((value-seconds)*float64(time.Second))).UTC()
}
