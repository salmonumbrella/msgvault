package carddav

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"go.kenn.io/msgvault/internal/netguard"
	"go.kenn.io/msgvault/internal/vcard"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

var errDAVRequest = errors.New("invalid or unsupported DAV request")

type davNode struct {
	name     PropertyName
	attrs    map[string]string
	children []*davNode
	text     strings.Builder
}

func dav(local string) PropertyName  { return PropertyName{Namespace: davNamespace, Local: local} }
func card(local string) PropertyName { return PropertyName{Namespace: cardDAVNamespace, Local: local} }

// Decode only the small DAV request grammar. Bound the tree before allocating
// descendants, and never expand directives or load external resources.
func readDAVRequest(r io.Reader) (*davNode, error) {
	limits := DefaultXMLLimits()
	body, err := io.ReadAll(io.LimitReader(r, limits.MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limits.MaxBytes {
		return nil, ErrXMLLimit
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, io.EOF
	}
	root := &davNode{}
	stack := []*davNode{root}
	dec := xml.NewDecoder(bytes.NewReader(body))
	count := 0
	ignoredDepth := 0
	syncReport := false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errDAVRequest
		}
		n := stack[len(stack)-1]
		switch t := tok.(type) {
		case xml.Directive:
			return nil, errDAVRequest
		case xml.ProcInst:
			if t.Target != "xml" || count != 0 {
				return nil, errDAVRequest
			}
		case xml.StartElement:
			count++
			if count > limits.MaxElements || len(stack) > limits.MaxDepth {
				return nil, ErrXMLLimit
			}
			if len(stack) == 1 {
				syncReport = t.Name.Space == davNamespace && t.Name.Local == "sync-collection"
			}
			name := PropertyName{Namespace: t.Name.Space, Local: t.Name.Local}
			// Count the entire subtree against the XML limits even when
			// its root is unexpected in this position (RFC 4918 §17).
			if ignoredDepth > 0 || syncReport && !expectedSyncChild(len(stack), n.name, name) {
				ignoredDepth++
				stack = append(stack, n)
				continue
			}
			child := &davNode{name: name, attrs: map[string]string{}}
			for _, a := range t.Attr {
				if a.Name.Space == "xmlns" || a.Name.Local == "xmlns" {
					continue
				}
				if syncReport && !syncSelectorAttribute(n.name, child.name, a.Name) {
					continue
				}
				if _, ok := child.attrs[a.Name.Local]; ok || a.Name.Space != "" {
					return nil, errDAVRequest
				}
				child.attrs[a.Name.Local] = a.Value
			}
			n.children = append(n.children, child)
			stack = append(stack, child)
		case xml.EndElement:
			if ignoredDepth > 0 {
				ignoredDepth--
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if ignoredDepth > 0 {
				continue
			}
			if n.name == dav("href") || n.name == card("text-match") || n.name == card("nresults") || n.name == dav("nresults") || n.name == SyncTokenProperty || n.name == dav("sync-level") {
				n.text.Write(t)
			} else if len(bytes.TrimSpace(t)) != 0 {
				return nil, errDAVRequest
			}
		}
	}
	if len(root.children) != 1 {
		return nil, errDAVRequest
	}
	return root.children[0], nil
}

// A direct child of DAV:prop requests a property in any namespace. A
// property with a grammar element's name does not start that grammar again.
func expectedSyncChild(depth int, parent, child PropertyName) bool {
	switch depth {
	case 1:
		return true
	case 2:
		return child == SyncTokenProperty || child == dav("sync-level") || child == dav("limit") || child == dav("prop")
	case 3:
		return parent == dav("prop") || parent == dav("limit") && child == dav("nresults")
	case 4:
		return parent == AddressDataProperty && child == card("prop")
	}
	return false
}

// These are the only attributes with meaning in a sync-collection request.
func syncSelectorAttribute(parent, element PropertyName, attr xml.Name) bool {
	if attr.Space != "" {
		return false
	}
	switch element {
	case AddressDataProperty:
		return attr.Local == "content-type" || attr.Local == "version"
	case card("prop"):
		return parent == AddressDataProperty && (attr.Local == "name" || attr.Local == "novalue")
	}
	return false
}

type davRequest struct {
	report         bool
	syncCollection bool
	token          string
	hrefOnly       bool
	fields         map[string]bool // property name to novalue
	props          []PropertyName
	include        []PropertyName
	namesOnly      bool
	uids           []string
	filter         *davNode
	limit          int
}

func parseDAVResourceURI(ref string) (*url.URL, bool) {
	u, err := url.Parse(ref)
	if err != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || u.User != nil {
		return nil, false
	}
	return u, u.IsAbs() || strings.HasPrefix(ref, "/") && u.Host == ""
}

func memberUID(path string) (string, bool) {
	name, ok := strings.CutPrefix(path, peoplePath)
	if !ok || strings.Contains(name, "/") {
		return "", false
	}
	raw, ok := strings.CutSuffix(name, ".vcf")
	uid, err := url.PathUnescape(raw)
	return uid, ok && err == nil && uid != "" && !strings.ContainsAny(uid, "\x00\r\n")
}

func parseDAVRequest(r io.Reader, report bool, origin *url.URL) (davRequest, error) {
	q := davRequest{report: report}
	root, err := readDAVRequest(r)
	if errors.Is(err, io.EOF) {
		if report {
			return q, errDAVRequest
		}
		return q, nil
	}
	if err != nil {
		return q, err
	}
	if len(root.attrs) > 0 {
		return q, errDAVRequest
	}
	multi := root.name == card("addressbook-multiget")
	query := root.name == card("addressbook-query")
	q.syncCollection = report && root.name == dav("sync-collection")
	if report && !multi && !query && !q.syncCollection || !report && root.name != dav("propfind") {
		return q, errDAVRequest
	}
	selected, hasToken, hasLevel := false, false, false
	seenUIDs := make(map[string]bool)
	for _, n := range root.children {
		if len(n.attrs) > 0 && n.name != card("filter") {
			return q, errDAVRequest
		}
		switch n.name {
		case SyncTokenProperty:
			if !q.syncCollection || hasToken || len(n.children) > 0 {
				return q, errDAVRequest
			}
			hasToken = true
			q.token = strings.TrimSpace(n.text.String())
		case dav("sync-level"):
			level := strings.TrimSpace(n.text.String())
			if !q.syncCollection || hasLevel || len(n.children) > 0 || level != "1" && level != "infinite" {
				return q, errDAVRequest
			}
			hasLevel = true
		case dav("prop"), dav("allprop"), dav("propname"):
			if selected || q.syncCollection && n.name != dav("prop") {
				return q, errDAVRequest
			}
			selected = true
			q.namesOnly = n.name == dav("propname")
			if n.name != dav("prop") && len(n.children) > 0 {
				return q, errDAVRequest
			}
			if n.name == dav("prop") {
				q.props = []PropertyName{}
			}
			for _, p := range n.children {
				if strings.TrimSpace(p.text.String()) != "" || p.name == AddressDataProperty && slices.Contains(q.props, p.name) {
					return q, errDAVRequest
				}
				if len(p.children) > 0 {
					if !report || p.name != AddressDataProperty {
						return q, errDAVRequest
					}
					q.fields, err = parseAddressFields(p.children)
					if err != nil {
						return q, err
					}
				}
				for k, v := range p.attrs {
					supported := k == "content-type" && v == "text/vcard" || k == "version" && v == "3.0"
					if !report || p.name != AddressDataProperty || !supported {
						return q, errDAVRequest
					}
				}
				q.props = append(q.props, p.name)
			}
		case dav("include"):
			if report || !selected || q.namesOnly || q.props != nil || q.include != nil || len(n.children) == 0 {
				return q, errDAVRequest
			}
			seen := make(map[PropertyName]bool)
			for _, p := range n.children {
				if len(p.attrs)+len(p.children) != 0 || strings.TrimSpace(p.text.String()) != "" {
					return q, errDAVRequest
				}
				if !seen[p.name] {
					seen[p.name] = true
					q.include = append(q.include, p.name)
				}
			}
		case dav("href"):
			if !multi || len(n.children) > 0 {
				return q, errDAVRequest
			}
			u, valid := parseDAVResourceURI(strings.TrimSpace(n.text.String()))
			if !valid || u.Opaque != "" || u.IsAbs() && !netguard.SameOrigin(origin, u) {
				return q, errDAVRequest
			}
			uid, ok := memberUID(u.EscapedPath())
			if !ok {
				return q, errDAVRequest
			}
			if seenUIDs[uid] {
				continue
			}
			seenUIDs[uid] = true
			q.uids = append(q.uids, uid)
			if len(q.uids) > DefaultXMLLimits().MaxResponses {
				return q, ErrXMLLimit
			}
		case card("filter"):
			if !query || q.filter != nil || !validFilter(n) {
				return q, errDAVRequest
			}
			q.filter = n
		case card("limit"), dav("limit"):
			allowed := query && n.name == card("limit") || q.syncCollection && n.name == dav("limit")
			results := PropertyName{Namespace: n.name.Namespace, Local: "nresults"}
			if !allowed || q.limit != 0 || len(n.children) != 1 || n.children[0].name != results ||
				len(n.children[0].children)+len(n.children[0].attrs) > 0 {
				return q, errDAVRequest
			}
			limit, err := strconv.ParseUint(strings.TrimSpace(n.children[0].text.String()), 10, 31)
			if err != nil || limit == 0 {
				return q, errDAVRequest
			}
			q.limit = int(limit)
		default:
			return q, errDAVRequest
		}
	}
	if q.syncCollection && (!hasLevel || !hasToken || !selected) {
		return q, errDAVRequest
	}
	q.hrefOnly = report && !selected
	if !report && !selected || multi && len(q.uids) == 0 || query && q.filter == nil {
		return q, errDAVRequest
	}
	return q, nil
}

func parseAddressFields(children []*davNode) (map[string]bool, error) {
	fields := make(map[string]bool, len(children))
	for _, field := range children {
		name := strings.ToUpper(field.attrs["name"])
		if _, duplicate := fields[name]; duplicate || field.name != card("prop") || len(field.children) != 0 || name == "" {
			return nil, errDAVRequest
		}
		for key, value := range field.attrs {
			if key != "name" && (key != "novalue" || value != "yes" && value != "no") {
				return nil, errDAVRequest
			}
		}
		fields[name] = field.attrs["novalue"] == "yes"
	}
	return fields, nil
}

func validFilter(n *davNode) bool {
	if n.name == card("is-not-defined") {
		return len(n.attrs)+len(n.children) == 0
	}
	if n.name == card("text-match") {
		for k, v := range n.attrs {
			switch k {
			case "collation":
				if v != "i;unicode-casemap" && v != "i;ascii-casemap" && v != "i;octet" {
					return false
				}
			case "negate-condition":
				if v != "yes" && v != "no" {
					return false
				}
			case "match-type":
				if v != "contains" && v != "equals" && v != "starts-with" && v != "ends-with" {
					return false
				}
			default:
				return false
			}
		}
		return len(n.children) == 0
	}
	if n.name != card("filter") && n.attrs["name"] == "" {
		return false
	}
	for k, v := range n.attrs {
		if k == "name" && n.name != card("filter") {
			continue
		}
		if k != "test" || n.name == card("param-filter") || v != "anyof" && v != "allof" {
			return false
		}
	}
	for _, c := range n.children {
		switch n.name {
		case card("filter"):
			if c.name != card("prop-filter") {
				return false
			}
		default:
			if c.name == card("is-not-defined") {
				return len(n.children) == 1 && validFilter(c)
			}
			if c.name != card("text-match") && (n.name != card("prop-filter") || c.name != card("param-filter")) {
				return false
			}
			if n.name == card("param-filter") && len(n.children) > 1 {
				return false
			}
		}
		if !validFilter(c) {
			return false
		}
	}
	return true
}

func (n *davNode) combine(match func(*davNode) bool) bool {
	all := n.attrs["test"] == "allof"
	for _, c := range n.children {
		if match(c) != all {
			return !all
		}
	}
	return all || len(n.children) == 0
}

func (n *davNode) absent() bool {
	return len(n.children) == 1 && n.children[0].name == card("is-not-defined")
}

func (q davRequest) addressData(env vcard.ResourceEnvelope) ([]byte, error) {
	var selected vcard.Card
	for _, occ := range env.PropertyTree {
		p := occ.Property
		omitValue, ok := q.fields[strings.ToUpper(p.Name)]
		if !ok {
			continue
		}
		if omitValue {
			p.RawValue = ""
		}
		selected.Properties = append(selected.Properties, p)
	}
	return vcard.Marshal(vcard.Document{Cards: []vcard.Card{selected}})
}

func (n *davNode) matches(env vcard.ResourceEnvelope) bool {
	if n == nil || len(n.children) == 0 {
		return true
	}
	return n.combine(func(f *davNode) bool {
		for _, occ := range env.PropertyTree {
			p := occ.Property
			if !strings.EqualFold(p.Name, f.attrs["name"]) {
				continue
			}
			if f.absent() {
				return false
			}
			if f.combine(func(c *davNode) bool {
				if c.name == card("text-match") {
					value, err := vcard.UnescapeText(p.RawValue)
					if err != nil {
						value = p.RawValue
					}
					return c.matchText(value)
				}
				for _, param := range p.Parameters {
					if !strings.EqualFold(param.Name, c.attrs["name"]) {
						continue
					}
					if c.absent() {
						return false
					}
					if len(c.children) == 0 {
						return true
					}
					for _, v := range param.Values {
						if c.children[0].matchText(v.Decoded) {
							return true
						}
					}
				}
				return c.absent()
			}) {
				return true
			}
		}
		return f.absent()
	})
}

func (n *davNode) matchText(value string) bool {
	fold := func(s string) string {
		switch n.attrs["collation"] {
		case "i;octet":
			return s
		case "i;ascii-casemap":
			return strings.Map(func(r rune) rune {
				if r >= 'A' && r <= 'Z' {
					return r + 32
				}
				return r
			}, s)
		default:
			return norm.NFKC.String(cases.Fold().String(norm.NFKC.String(s)))
		}
	}
	a, b := fold(value), fold(n.text.String())
	var ok bool
	switch n.attrs["match-type"] {
	case "equals":
		ok = a == b
	case "starts-with":
		ok = strings.HasPrefix(a, b)
	case "ends-with":
		ok = strings.HasSuffix(a, b)
	default:
		ok = strings.Contains(a, b)
	}
	return ok != (n.attrs["negate-condition"] == "yes")
}
