// Package notedates reads English calendar dates in follow-up notes.
package notedates

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Match locates the date phrase at byte offsets [Start, End).
type Match struct {
	Date       string
	Start, End int
}

const (
	bareWeekday = `(?:mon(?:day)?|tue(?:sday|s)?|wednesday|thu(?:rsday|rs|r)?|fri(?:day)?|saturday|sunday)`
	weekday     = `(?:` + bareWeekday + `|wed|sat|sun)`
	month       = `(?:january|february|march|april|may|june|july|august|september|october|november|december|` +
		`(?:jan|feb|mar|apr|jun|jul|aug|sept?|oct|nov|dec)\.?)`
	weekdayJoin = `(?:\.?,\s*|\s*-\s*|\s+)`
	dayNumber   = `[0-9]{1,2}(?:st|nd|rd|th)?`
	separator   = `(?:,\s*|\s+)`
	monthDay    = `(?:` + month + `\s+` + dayNumber + `|` + dayNumber + `\s+` + month + `)`
	isoTail     = `-[0-9]{2}-[0-9]{2}`

	// Capture the date without its weekday, the month and day alone,
	// and any ISO suffix after what looked like a year.
	written = `(?:(?:(?:this|next)\s+)?` + weekday + weekdayJoin + `)?` +
		`([0-9]{4}` + isoTail + `|(` + monthDay + `)(?:` + separator + `[0-9]{4}(` + isoTail + `)?)?)`
)

var phrase = regexp.MustCompile(`(?i)\b(?:` + written + `|today|(?:(?:the\s+)?day\s+after\s+)?tomorrow|next\s+(?:week|month|` + weekday + `)|` +
	weekday + `\s+next\s+week|this\s+` + weekday + `|` + bareWeekday +
	`|in\s+(?:an?|[0-9]{1,3})\s+(?:days?|weeks?|months?))\b`)

var unclearBefore = regexp.MustCompile(`(?i)(?:\b(?:from|after|before|since|until|till|every|each|other|last|first|second|third|fourth)\s+(?:the\s+)?|` +
	`\b(?:weekly|(?:weeks?|fortnight)\s+on)\s+|` +
	`\b(?:not|don['’]t|never)\s+(?:\p{L}+\s+){0,2}|\d\.)$`)
var unclearAfter = regexp.MustCompile(`(?i)^(?:\s+(?:hrs?|hours|week|fortnight)\b|\s*[-–—]\s*` + dayNumber + `\b|[\s,.:(–—-]*(?:` +
	`(?:(?:from|after|before)\s+)?` + phrase.String() + `|of\b|the\s+\d|\d{1,2}(?:[/.\-]\d{1,2}|st|nd|rd|th)\b))`)

func unclearDate(before, after string) bool {
	return unclearBefore.MatchString(before) || unclearAfter.MatchString(after)
}

// Find returns the first valid phrase relative to today's local calendar day.
func Find(text string, today time.Time) (Match, bool) {
	y, m, d := today.Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	for pos := 0; ; {
		span := phrase.FindStringSubmatchIndex(text[pos:])
		if span == nil {
			return Match{}, false
		}
		start, end := pos+span[0], pos+span[1]
		from := start
		if span[2] >= 0 {
			from = pos + span[2]
		}
		// Leave a separate ISO date for the next pass if this date fails.
		if span[6] >= 0 {
			end = pos + span[5]
		}
		pos = end
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		after, _ := utf8.DecodeRuneInString(text[end:])
		if unicode.IsLetter(before) || unicode.IsNumber(before) ||
			unicode.IsLetter(after) || unicode.IsNumber(after) || after == '\'' || after == '’' {
			continue
		}
		date, ok := parse(strings.ToLower(text[from:end]), day)
		if ok && !date.Before(day) {
			if unclearDate(text[:start], text[end:]) {
				return Match{}, false
			}
			return Match{date.Format(time.DateOnly), start, end}, true
		}
	}
}

func parse(value string, today time.Time) (time.Time, bool) {
	words := strings.Fields(strings.Replace(value, ",", " ", 1))
	if words[0] == "this" {
		words = words[1:]
	} else if len(words) == 3 && words[1] == "next" {
		words = []string{"next", words[0]}
	}
	switch words[0] {
	case "today":
		return today, true
	case "the", "day":
		return today.AddDate(0, 0, 2), true
	case "tomorrow":
		return today.AddDate(0, 0, 1), true
	case "in":
		n, err := strconv.Atoi(words[1])
		if words[1] == "a" || words[1] == "an" {
			n = 1
		} else if err != nil || n < 1 || n > 365 {
			return time.Time{}, false
		}
		switch strings.TrimSuffix(words[2], "s") {
		case "month":
			last := time.Date(today.Year(), today.Month()+time.Month(n)+1, 0, 0, 0, 0, 0, time.UTC)
			return last.AddDate(0, 0, min(0, today.Day()-last.Day())), true
		case "week":
			n *= 7
		}
		return today.AddDate(0, 0, n), true
	case "next":
		if words[1] == "month" {
			return today.AddDate(0, 1, 1-today.Day()), true
		}
		monday := today.AddDate(0, 0, 7-mondayIndex(today.Weekday()))
		if words[1] == "week" {
			return monday, true
		}
		return monday.AddDate(0, 0, mondayIndex(readWeekday(words[1]))), true
	}
	if len(words) == 1 {
		if strings.Contains(value, "-") {
			date, err := time.Parse(time.DateOnly, value)
			return date, err == nil
		}
		delta := int(readWeekday(words[0])) - int(today.Weekday())
		if delta <= 0 {
			delta += 7
		}
		return today.AddDate(0, 0, delta), true
	}
	if '0' <= words[0][0] && words[0][0] <= '9' {
		words[0], words[1] = words[1], words[0]
	}
	mon, err := time.Parse("Jan", words[0][:3])
	if err != nil {
		return time.Time{}, false
	}
	day, _ := strconv.Atoi(strings.TrimRight(words[1], "stndrh"))
	year := today.Year()
	if len(words) == 3 {
		year, err = strconv.Atoi(words[2])
		if err != nil {
			return time.Time{}, false
		}
	} else if mon.Month() < today.Month() || mon.Month() == today.Month() && day < today.Day() {
		year++
	}
	date := time.Date(year, mon.Month(), day, 0, 0, 0, 0, time.UTC)
	return date, date.Day() == day
}

func mondayIndex(day time.Weekday) int { return (int(day) + 6) % 7 }

// readWeekday receives a weekday already matched by phrase.
func readWeekday(word string) time.Weekday {
	for d := time.Sunday; d <= time.Saturday; d++ {
		if strings.EqualFold(d.String()[:3], word[:3]) {
			return d
		}
	}
	return time.Sunday
}

const MaxReminderTitleRunes = 500

// ReminderTitle removes the phrase and its connecting words, preserving
// phrasal verbs such as "check in" on either side of the date.
func ReminderTitle(text string, m Match) string {
	const separators = " ,;:.-"
	left := strings.Fields(text[:m.Start])
	connector := func(word string) bool {
		switch strings.ToLower(word) {
		case "on", "at", "by", "for", "with", "to":
			return true
		}
		return strings.EqualFold(word, "the") && (len(left) <= 1 || strings.Trim(text[m.End:], separators+"!?") == "")
	}
	for len(left) > 0 && connector(left[len(left)-1]) {
		left = left[:len(left)-1]
	}
	title := strings.TrimSpace(strings.TrimRight(strings.Join(left, " "), ",") + text[m.End:])
	title = strings.TrimLeft(strings.TrimRight(title, separators), separators+"!?")
	if len(left) == 0 {
		for word := range strings.FieldsSeq(title) {
			if !connector(word) && !strings.EqualFold(word, "in") {
				break
			}
			title = strings.TrimSpace(strings.TrimPrefix(title, word))
		}
	}
	if title == "" {
		return "Follow up"
	}
	first, size := utf8.DecodeRuneInString(title)
	return string(unicode.ToUpper(first)) + title[size:]
}
