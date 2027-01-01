package store

import (
	"regexp"
	"slices"
	"strconv"
)

var noteMention = regexp.MustCompile(`@\[([^\]\r\n]+)\]\(person:([0-9]+)\)`)

// ParseNoteMentions returns the sorted, unique person IDs explicitly tagged in body.
func ParseNoteMentions(body string) []int64 {
	var ids []int64
	for _, match := range noteMention.FindAllStringSubmatch(body, -1) {
		if id, err := strconv.ParseInt(match[2], 10, 64); err == nil && id > 0 {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// PlainNoteText renders mentions for readers without person links.
func PlainNoteText(body string) string {
	return replaceNoteMentions(body, func(label string) string { return "@" + label })
}

func NoteTextWithoutMentions(body string) string {
	return replaceNoteMentions(body, func(string) string { return "\n" })
}

func replaceNoteMentions(body string, replace func(string) string) string {
	return noteMention.ReplaceAllStringFunc(body, func(token string) string {
		match := noteMention.FindStringSubmatch(token)
		if id, err := strconv.ParseInt(match[2], 10, 64); err == nil && id > 0 {
			return replace(match[1])
		}
		return token
	})
}
