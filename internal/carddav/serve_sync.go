package carddav

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/vcard"
)

func (s *davStream) syncCollection(ctx context.Context, st *store.Store, device string) error {
	q := s.request
	wantCard := slices.Contains(q.props, AddressDataProperty)
	next, more, err := st.VisitCardDAVChanges(ctx, device, q.token, q.limit, wantCard, func(uid, hash string, snap *store.PersonVCardSnapshot) error {
		href := cardPath(uid)
		if hash == "" {
			return s.response(href, nil, "", true)
		}
		if !wantCard {
			return s.liveMember(href, vcard.ResourceEnvelope{ETag: `"` + hash + `"`})
		}
		env, err := localCard(snap)
		if err != nil {
			return err
		}
		return s.liveMember(href, env)
	})
	if err != nil {
		return err
	}
	if more {
		if err := s.overflow(); err != nil {
			return err
		}
	}
	if err := s.emit(value(SyncTokenProperty, next)); err != nil {
		return err
	}
	return s.finish()
}

// A DAV If list is a conjunction. Alternative lists for a resource are
// disjunctions. Only the People collection has a sync token and it has no ETag.
func matchBookCondition(header string, origin *url.URL, path, current string) bool {
	rest := strings.TrimSpace(header)
	take := func(prefix string) bool {
		var ok bool
		rest, ok = strings.CutPrefix(rest, prefix)
		if ok && prefix != "<" {
			rest = strings.TrimSpace(rest)
		}
		return ok
	}
	read := func(end string) (string, bool) {
		v, tail, ok := strings.Cut(rest, end)
		rest = strings.TrimSpace(tail)
		return v, ok && v != ""
	}
	tagged := strings.HasPrefix(rest, "<")
	for {
		if tagged {
			if !take("<") {
				return false
			}
			ref, ok := read(">")
			u, err := url.Parse(ref)
			if !ok || err != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || u.User != nil || !u.IsAbs() && (!strings.HasPrefix(ref, "/") || u.Host != "") {
				return false
			}
			book := origin.ResolveReference(&url.URL{Path: peoplePath})
			if !SameCollectionURL(book, origin.ResolveReference(u)) {
				return false
			}
		}
		matched := false
		for take("(") {
			valid, nonempty := true, false
			for !take(")") {
				negate := take("Not")
				equal := false
				switch {
				case take("<"):
					token, ok := read(">")
					if !ok || !validDAVStateToken(token) {
						return false
					}
					equal = (tagged || path == peoplePath) && token == current
				case take("["):
					// Consume the complete quoted entity tag before the
					// closing bracket, since ']' itself is legal inside a tag.
					tag, tail, ok := strings.Cut(strings.TrimPrefix(rest, "W/"), `"`)
					if !ok || tag != "" {
						return false
					}
					opaque, tail, ok := strings.Cut(tail, `"`)
					if !ok {
						return false
					}
					for i := range len(opaque) {
						if opaque[i] <= 0x20 || opaque[i] == 0x7f {
							return false
						}
					}
					rest = strings.TrimSpace(tail)
					if !take("]") {
						return false
					}
				default:
					return false
				}
				nonempty = true
				valid = valid && equal != negate
			}
			if !nonempty {
				return false
			}
			matched = matched || valid
		}
		if !matched || rest == "" || !tagged {
			return matched && rest == ""
		}
	}
}

// url.Parse permits spaces and invalid escapes in an opaque URI. Reject
// those before a negated comparison can turn malformed input into a match.
func validDAVStateToken(token string) bool {
	u, err := url.Parse(token)
	if err != nil || !u.IsAbs() || strings.ContainsAny(token, "#<>\\^`{|}\"") {
		return false
	}
	// Only a bracketed host can contain literal square brackets.
	if strings.ContainsAny(token, "[]") && (!strings.HasPrefix(u.Host, "[") ||
		strings.Count(token, "[") != 1 || strings.Count(token, "]") != 1) {
		return false
	}
	for i := range len(token) {
		if token[i] <= 0x20 || token[i] >= 0x7f {
			return false
		}
	}
	_, err = url.PathUnescape(token)
	return err == nil
}
