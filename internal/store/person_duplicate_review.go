package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.kenn.io/kit/search/textmatch"
	"go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/namematch"
)

var generations = map[string]string{"jr": "Jr.", "sr": "Sr.", "ii": "II", "iii": "III", "iv": "IV"}

func nameWords(name string) []string {
	return strings.FieldsFunc(name, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	})
}

func fourLetters(word string) bool {
	n := 0
	for _, r := range word {
		if unicode.IsLetter(r) {
			n++
		}
	}
	return n >= 4
}

func duplicateName(name string) ([]string, string) {
	if strings.Contains(name, "@") || !strings.ContainsFunc(name, unicode.IsLetter) {
		return nil, ""
	}
	words := nameWords(textmatch.Fold(name))
	if n := len(words); n > 0 {
		if suffix := generations[words[n-1]]; suffix != "" {
			return words[:n-1], suffix
		}
	}
	return words, ""
}

func duplicateNameReason(left, right string) string {
	a, x := duplicateName(left)
	b, y := duplicateName(right)
	if len(a) < 2 || len(b) < 2 || x != y || a[len(a)-1] != b[len(b)-1] {
		return ""
	}
	if slices.Equal(a, b) {
		return "Same name"
	}
	if a[0] == b[0] {
		if len(a) > len(b) {
			a, b = b, a
			left, right = right, left
		}
		if len(a) == len(b) {
			return ""
		}
		written := func(name string) []string {
			words := strings.Fields(textmatch.Fold(name))
			for i, word := range words {
				words[i] = strings.TrimFunc(word, unicode.IsPunct)
			}
			return words
		}
		longer := written(right)
		if !slices.ContainsFunc(written(left), func(w string) bool { return !slices.Contains(longer, w) }) {
			return "Same name with a middle name added"
		}
	} else if fourLetters(a[0]) && fourLetters(b[0]) && namematch.AtMostOneWithoutNumberEdit(a[0], b[0]) {
		return "Names spelled nearly the same"
	}
	return ""
}

func sharedMailbox(email string) bool {
	local, _, _ := strings.Cut(strings.ToLower(email), "@")
	parts := strings.FieldsFunc(local, func(r rune) bool { return strings.ContainsRune(".-_+", r) })
	if len(parts) > 0 {
		switch parts[0] {
		case "admin", "billing", "contact", "hello", "help", "info", "mail", "office", "sales", "support", "team":
			return true
		}
	}
	return slices.ContainsFunc(mime.NoReplyMarkers, func(marker string) bool {
		rest, ok := strings.CutPrefix(local, marker)
		return ok && (rest == "" || strings.ContainsRune(".-_+", rune(rest[0])))
	}) || slices.Contains(parts, "family") || slices.Contains(parts, "household")
}

func (c *IdentityMatchCandidate) annotate(l, r duplicateFacts, holders map[int64]bool) {
	l.Detail, r.Detail = cmp.Or(l.Detail, l.employer), cmp.Or(r.Detail, r.employer)
	v := &PersonDuplicateReview{Left: l.PersonDuplicateSide, Right: r.PersonDuplicateSide, Tier: "check_carefully", Cautions: []string{}}
	c.Review = v
	warn := func(message string) { v.Cautions = append(v.Cautions, message) }
	a, x := duplicateName(l.Name)
	b, y := duplicateName(r.Name)
	if x != "" && y != "" && x != y {
		warn("One is " + min(x, y) + " and the other " + max(x, y))
	}
	v.Reason = map[IdentityMatchBasis]string{
		IdentityMatchEmail: "Same email address", IdentityMatchPhone: "Same phone number", IdentityMatchStableProviderID: "Same account ID",
		IdentityMatchConversationMembership: "Same conversations", IdentityMatchServiceScopeUsername: "Same username",
	}[c.Basis]
	switch c.Basis {
	case IdentityMatchServiceScopeUsername, IdentityMatchConversationMembership:
		return
	case IdentityMatchDisplayName:
		v.Reason = "Similar names"
		if c.savedPair() {
			if reason := duplicateNameReason(l.Name, r.Name); reason != "" {
				v.Reason = reason
				if reason != "Names spelled nearly the same" {
					v.Tier = "likely"
				}
			}
		}
		different := func(a, b string) bool { return a != "" && b != "" && !strings.EqualFold(a, b) }
		org := different(l.employer, r.employer)
		place := func(s string) string { v, _, _ := strings.Cut(s, ","); return strings.TrimSpace(v) }
		city := different(place(l.place), place(r.place))
		switch {
		case org && city:
			warn("Different organizations and places")
		case org:
			warn("Different organizations")
		case city:
			warn("Different places")
		}
	case IdentityMatchEmail, IdentityMatchPhone, IdentityMatchStableProviderID:
		if c.savedPair() && c.Basis != IdentityMatchStableProviderID && (!holders[c.LeftID] || !holders[c.RightID]) {
			v.Reason = "Email not on both people"
			if c.Basis == IdentityMatchPhone {
				v.Reason = "Phone not on both people"
			}
			return
		}
		v.Tier = "very_likely"
		initial := func(a, b string) bool { return utf8.RuneCountInString(a) == 1 && strings.HasPrefix(b, a) }
		if len(a) > 0 && len(b) > 0 && !slices.Contains(b[:len(b)-1], a[0]) && !slices.Contains(a[:len(a)-1], b[0]) &&
			!initial(a[0], b[0]) && !initial(b[0], a[0]) && !namematch.AtMostOneWithoutNumberEdit(a[0], b[0]) {
			warn("First names differ: " + nameWords(l.Name)[0] + " and " + nameWords(r.Name)[0])
		}
		if n := len(holders); n > 2 {
			warn(fmt.Sprintf("%d people share this %s", n, strings.TrimPrefix(v.Reason, "Same ")))
		}
		if c.Basis == IdentityMatchEmail && c.NormalizedValue != nil && sharedMailbox(*c.NormalizedValue) {
			warn("A shared inbox")
		}
	}
	if len(v.Cautions) > 0 || c.LeftKind == IdentityMatchCardDAVResource { // a card has no facts to compare
		v.Tier = "check_carefully"
	}
}

func (s *Store) annotateMatches(ctx context.Context, tx *loggedTx, page []IdentityMatchCandidate) error {
	if len(page) == 0 {
		return nil
	}
	d, err := s.duplicateIndex(ctx, tx, page)
	if err != nil {
		return err
	}
	for i := range page {
		c := &page[i]
		var holders map[int64]bool
		if c.NormalizedValue != nil {
			holders = d.holders[duplicateKey{c.Basis, *c.NormalizedValue}]
		}
		c.annotate(*d.side(c.LeftKind, c.LeftID), *d.side(c.RightKind, c.RightID), holders)
	}
	return nil
}
