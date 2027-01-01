package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/namematch"
)

var generations = map[string]string{"jr": "Jr.", "sr": "Sr.", "ii": "II", "iii": "III", "iv": "IV"}

func duplicateName(name string) ([]string, string) {
	if strings.Contains(name, "@") || !strings.ContainsFunc(name, unicode.IsLetter) {
		return nil, ""
	}
	words := directoryTokens(name)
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
		}
		if len(a) < len(b) && !slices.ContainsFunc(a, func(w string) bool { return !slices.Contains(b, w) }) {
			return "Same name with a middle name added"
		}
	} else if utf8.RuneCountInString(a[0]) >= 4 && utf8.RuneCountInString(b[0]) >= 4 && namematch.AtMostOneWithoutNumberEdit(a[0], b[0]) {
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
	return mime.IsNoReplyAddress(email) || slices.Contains(parts, "family") || slices.Contains(parts, "household")
}

func (c *IdentityMatchCandidate) annotate(l, r duplicateFacts, holders int) {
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
		v.Tier = "very_likely"
		initial := func(a, b string) bool { return utf8.RuneCountInString(a) == 1 && strings.HasPrefix(b, a) }
		if len(a) > 0 && len(b) > 0 && !initial(a[0], b[0]) && !initial(b[0], a[0]) && !namematch.AtMostOneWithoutNumberEdit(a[0], b[0]) {
			first := func(name string) string {
				return strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) })[0]
			}
			warn("First names differ: " + first(l.Name) + " and " + first(r.Name))
		}
		if holders > 2 {
			warn(fmt.Sprintf("%d people share this %s", holders, strings.TrimPrefix(v.Reason, "Same ")))
		}
		if c.Basis == IdentityMatchEmail && c.NormalizedValue != nil && sharedMailbox(*c.NormalizedValue) {
			warn("A shared inbox")
		}
	}
	if len(v.Cautions) > 0 {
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
		n := 0
		if c.NormalizedValue != nil {
			n = len(d.holders[duplicateKey{c.Basis, *c.NormalizedValue}])
		}
		c.annotate(*d.side(c.LeftKind, c.LeftID), *d.side(c.RightKind, c.RightID), n)
	}
	return nil
}
