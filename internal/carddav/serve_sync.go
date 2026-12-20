package carddav

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"go.kenn.io/msgvault/internal/store"
)

var errDAVPrecondition = errors.New("DAV precondition failed")

func (s *davStream) syncCollection(ctx context.Context, st *store.Store, device string, origin *url.URL, condition string) error {
	q := s.request
	check := func(current string) error {
		if condition != "" && !matchBookCondition(condition, origin, current) {
			return errDAVPrecondition
		}
		return nil
	}
	next, more, err := st.VisitCardDAVChanges(ctx, device, q.token, q.limit, check, func(uid string, snap *store.PersonVCardSnapshot) error {
		href := cardPath(uid)
		if snap == nil {
			return s.response(href, nil, "", true)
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
func matchBookCondition(header string, origin *url.URL, current string) bool {
	rest := strings.TrimSpace(header)
	take := func(prefix string) bool {
		var ok bool
		rest, ok = strings.CutPrefix(rest, prefix)
		if ok {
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
					if !ok {
						return false
					}
					equal = token == current
				case take("["):
					tag, ok := read("]")
					if !ok || !strings.HasSuffix(tag, "\"") || !(strings.HasPrefix(tag, "\"") || strings.HasPrefix(tag, "W/\"")) {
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
