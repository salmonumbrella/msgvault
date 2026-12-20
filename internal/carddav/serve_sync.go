package carddav

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"go.kenn.io/msgvault/internal/netguard"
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
			return s.liveMember(href, vcard.ResourceEnvelope{ETag: vcard.ETagForContentHash(hash)})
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

func parseDAVResourceTag(ref string) (*url.URL, bool) {
	u, err := url.Parse(ref)
	if err != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || u.User != nil {
		return nil, false
	}
	return u, u.IsAbs() || strings.HasPrefix(ref, "/") && u.Host == ""
}

// Conditions in one list must all match. Any list can satisfy If, even
// across tagged resources, but malformed trailing input invalidates it all.
func matchBookCondition(ctx context.Context, st *store.Store, header string, origin *url.URL, path, current string) (bool, error) {
	rest := strings.TrimSpace(header)
	take := func(prefix string) bool {
		var ok bool
		rest, ok = strings.CutPrefix(rest, prefix)
		if ok && prefix != "<" && prefix != "[" {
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
	matched := false
	for {
		resource := path
		local := true
		if tagged {
			if !take("<") {
				return false, nil
			}
			ref, ok := read(">")
			u, valid := parseDAVResourceTag(ref)
			if !ok || !valid {
				return false, nil
			}
			resolved := origin.ResolveReference(u)
			local = netguard.SameOrigin(origin, resolved)
			resource = resolved.EscapedPath()
			if resource == strings.TrimSuffix(peoplePath, "/") {
				resource = peoplePath
			}
		}
		uid, member := memberUID(resource)
		var etag string
		loaded, hasList := false, false
		for take("(") {
			hasList = true
			valid, nonempty := true, false
			for !take(")") {
				negate := take("Not")
				var equal bool
				switch {
				case take("<"):
					token, ok := read(">")
					if !ok || !validDAVStateToken(token) {
						return false, nil
					}
					equal = resource == peoplePath && token == current
				case take("["):
					tag, tail, ok := cutDAVETag(rest)
					if !ok {
						return false, nil
					}
					rest = tail
					if !take("]") {
						return false, nil
					}
					if local && member && !loaded && !matched {
						hash, err := st.CardDAVExportHash(ctx, uid)
						if err != nil {
							return false, err
						}
						if hash != "" {
							etag = vcard.ETagForContentHash(hash)
						}
						loaded = true
					}
					equal = etag == tag
				default:
					return false, nil
				}
				nonempty = true
				valid = valid && equal != negate
			}
			if !nonempty {
				return false, nil
			}
			matched = matched || local && valid
		}
		if !hasList || rest == "" || !tagged {
			return hasList && matched && rest == "", nil
		}
	}
}

// Consume the quoted tag before looking for ']', which is legal inside
// the opaque value. Weak comparison ignores the optional W/ prefix.
func cutDAVETag(input string) (string, string, bool) {
	tag := strings.TrimPrefix(input, "W/")
	value, ok := strings.CutPrefix(tag, `"`)
	if !ok {
		return "", "", false
	}
	opaque, tail, ok := strings.Cut(value, `"`)
	if !ok {
		return "", "", false
	}
	for i := range len(opaque) {
		if opaque[i] <= 0x20 || opaque[i] == 0x7f {
			return "", "", false
		}
	}
	return tag[:len(opaque)+2], tail, true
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
