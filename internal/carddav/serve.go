package carddav

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/vcard"
)

const (
	davRoot       = "/dav/"
	principalPath = "/dav/principal/"
	homePath      = "/dav/books/"
	peoplePath    = "/dav/books/people/"
)

var ctagProperty = PropertyName{Namespace: "http://calendarserver.org/ns/", Local: "getctag"}

type ExportPreview struct {
	VCard         string `json:"vcard"`
	ApprovalToken string `json:"approval_token"`
}

func cardPath(uid string) string { return peoplePath + url.PathEscape(uid) + ".vcf" }

func init() {
	store.RegisterCardDAVBodyHash(func(snap *store.PersonVCardSnapshot) (string, error) {
		env, err := localCard(snap)
		return env.ContentHash, err
	})
}

func localCard(snap *store.PersonVCardSnapshot) (vcard.ResourceEnvelope, error) {
	// Display order is UI metadata and can change without a projection bump.
	// Keep the local wire order stable without changing provider snapshots.
	local := *snap
	local.Attributes = slices.Clone(snap.Attributes)
	slices.SortFunc(local.Attributes, func(a, b store.PersonVCardAttribute) int {
		return strings.Compare(a.Definition.UniversalID, b.Definition.UniversalID)
	})
	env, err := freshProjection(&local, cardPath(snap.Profile.Person.VCardUID), "carddav:local")
	if err != nil {
		return vcard.ResourceEnvelope{}, err
	}
	// Normalize before line folding and hashing so XML reports and GET agree.
	hasName := false
	for i := range env.PropertyTree {
		p := &env.PropertyTree[i].Property
		hasName = hasName || strings.EqualFold(p.Name, "N")
		p.RawValue = strings.Map(xmlCardRune, p.RawValue)
		for _, param := range p.Parameters {
			for j := range param.Values {
				v := &param.Values[j]
				v.Raw = strings.Map(xmlCardRune, v.Raw)
				v.Decoded = strings.Map(xmlCardRune, v.Decoded)
			}
		}
	}
	if !hasName {
		// vCard 3 requires N even when only a display name is known.
		env, err = env.MergeProperties([]vcard.PropertyEdit{{Property: vcard.Property{Name: "N", RawValue: ";;;;"}}})
		if err != nil {
			return vcard.ResourceEnvelope{}, err
		}
	}
	return env.PrepareWireRender(vcard.Version30)
}

func xmlCardRune(r rune) rune {
	if r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0xfffe || r == 0xffff {
		return '\uFFFD'
	}
	return r
}

// ReviewExport never borrows a provider's approval, book, or resource envelope.
func ReviewExport(ctx context.Context, st *store.Store, id int64, enable bool, token string) (ExportPreview, error) {
	var preview ExportPreview
	err := st.ReviewCardDAVExport(ctx, id, enable, func(snap *store.PersonVCardSnapshot, revision int64) (string, error) {
		env, err := localCard(snap)
		if err != nil {
			return "", err
		}
		if err := checkPublicationPreviewSize(env.StoredBody); err != nil {
			return "", err
		}
		fence := store.CardDAVReviewArtifactFence{Kind: "local-export", PersonID: id, Href: env.Href, PersonFingerprint: snap.Fingerprint, InferenceRevision: revision, BodySHA256: env.ContentHash}
		preview = ExportPreview{VCard: string(env.StoredBody), ApprovalToken: store.CardDAVReviewToken(fence)}
		if enable && (token != "" || revision > 0) && token != preview.ApprovalToken {
			return "", store.ErrCardDAVReviewStale
		}
		return env.ContentHash, nil
	})
	return preview, err
}

func ServeDAV(w http.ResponseWriter, r *http.Request, st *store.Store, origin *url.URL, device string) {
	path := r.URL.EscapedPath()
	uid, member := memberUID(path)
	report := r.Method == "REPORT"
	var q davRequest
	var err error
	depth := r.Header.Get("Depth")
	switch r.Method {
	case http.MethodOptions:
		// Evaluate If before advertising capabilities.
	case http.MethodGet, http.MethodHead:
		if !member {
			http.NotFound(w, r)
			return
		}
	case "PROPFIND", "REPORT":
		if !member && path != davRoot && path != principalPath && path != homePath && path != peoplePath || report && path != peoplePath {
			http.NotFound(w, r)
			return
		}

		q, err = parseDAVRequest(r.Body, report, origin)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, ErrXMLLimit) {
				status = http.StatusRequestEntityTooLarge
			}
			http.Error(w, "Invalid or unsupported DAV request", status)
			return
		}
		if q.syncCollection && (depth != "" && depth != "0" || len(r.Header.Values("Depth")) > 1) {
			http.Error(w, "Expected Depth 0", http.StatusBadRequest)
			return
		}
		if depth != "" && depth != "0" && depth != "1" {
			http.Error(w, "Expected Depth 0 or 1", http.StatusForbidden)
			return
		}
		if member {
			q.uids = []string{uid}
		}
	default:
		http.Error(w, "Read only", http.StatusForbidden)
		return
	}
	// Pin any collection precondition and requested token to the same
	// snapshot as the response. Read the bounded request before opening it.
	ctx := r.Context()
	var current string
	// If is a single field. Only lists within that field are alternatives.
	conditions := r.Header.Values("If")
	if len(conditions) > 1 {
		http.Error(w, "DAV precondition failed", http.StatusPreconditionFailed)
		return
	}
	listsBook := path == peoplePath || path == homePath && depth == "1"
	wantToken := r.Method == "PROPFIND" && listsBook && (slices.Contains(q.props, SyncTokenProperty) || slices.Contains(q.include, SyncTokenProperty))
	release := func() {}
	if len(conditions) != 0 || wantToken {
		ctx, release, err = st.BeginReadSnapshotContext(ctx)
		if err == nil {
			defer release()
			current, err = st.CardDAVSyncToken(ctx, device)
		}
		if err != nil {
			http.Error(w, "Book unavailable", http.StatusInternalServerError)
			return
		}
		if len(conditions) != 0 {
			matched, err := matchBookCondition(ctx, st, conditions[0], origin, path, current)
			if err != nil {
				http.Error(w, "Book unavailable", http.StatusInternalServerError)
				return
			}
			if !matched {
				http.Error(w, "DAV precondition failed", http.StatusPreconditionFailed)
				return
			}
		}
	}
	if r.Method == http.MethodOptions {
		w.Header().Set("DAV", "1, addressbook")
		w.Header().Set("Allow", "OPTIONS, PROPFIND, REPORT, GET, HEAD")
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		var env vcard.ResourceEnvelope
		err := st.VisitCardDAVExports(ctx, []string{uid}, func(_ string, snap *store.PersonVCardSnapshot) error {
			if snap == nil {
				return nil
			}
			var err error
			env, err = localCard(snap)
			return err
		})
		// The entire representation is buffered. Release the conditional
		// snapshot before a slow client can block the response writer.
		release()
		if err != nil {
			http.Error(w, "Card unavailable", http.StatusInternalServerError)
			return
		}
		if env.StoredBody == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", env.ETag)
		w.Header().Set("Content-Type", "text/vcard; charset=utf-8")
		http.ServeContent(w, r, "contact.vcf", time.Time{}, bytes.NewReader(env.StoredBody))
		return
	}
	stream := davStream{w: w, enc: xml.NewEncoder(w), request: q, token: current}
	if q.syncCollection {
		err = stream.syncCollection(ctx, st, device)
	} else {
		err = stream.respond(ctx, st, path, depth == "1")
	}
	if err != nil {
		if stream.started {
			panic(http.ErrAbortHandler)
		}
		switch {
		case errors.Is(err, store.ErrCardDAVSyncToken):
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_ = stream.enc.Encode(element(dav("error"), element(dav("valid-sync-token"))))
		default:
			http.Error(w, "Book unavailable", http.StatusInternalServerError)
		}
	} else if !stream.started {
		http.NotFound(w, r)
	}
}

type davStream struct {
	w       http.ResponseWriter
	enc     *xml.Encoder
	started bool
	request davRequest
	token   string
}

func (s *davStream) respond(ctx context.Context, st *store.Store, path string, children bool) error {
	q := s.request
	if !q.report && q.uids == nil {
		paths := []string{path}
		if children {
			switch path {
			case davRoot:
				paths = append(paths, principalPath, homePath)
			case homePath:
				paths = append(paths, peoplePath)
			}
		}
		for _, p := range paths {
			var tag string
			if p == peoplePath {
				wantTag := !q.namesOnly && (q.props == nil || slices.Contains(q.props, ctagProperty))
				emit := path == peoplePath && children
				if wantTag || emit {
					var err error
					tag, err = s.members(ctx, st, wantTag, emit)
					if err != nil {
						return err
					}
				}
			}
			if err := s.response(p, nil, tag, false); err != nil {
				return err
			}
		}
	} else if children || q.uids != nil {
		// Depth zero excludes children, but explicit member hrefs still apply.
		_, err := s.members(ctx, st, false, true)
		if errors.Is(err, errResultLimit) {
			if err := s.overflow(); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	if !s.started && !q.report {
		return nil
	}
	return s.finish()
}

func (s *davStream) overflow() error {
	return s.emit(element(dav("response"), value(dav("href"), peoplePath), value(dav("status"), "HTTP/1.1 507 Insufficient Storage"), element(dav("error"), element(dav("number-of-matches-within-limits")))))
}

func (s *davStream) finish() error {
	if err := s.start(); err != nil {
		return err
	}
	if err := s.enc.EncodeToken(xml.EndElement{Name: xml.Name{Space: davNamespace, Local: "multistatus"}}); err != nil {
		return fmt.Errorf("end DAV multistatus: %w", err)
	}
	if err := s.enc.Flush(); err != nil {
		return fmt.Errorf("flush DAV multistatus: %w", err)
	}
	return nil
}

var errResultLimit = errors.New("query result limit reached")

// Emit members before the collection so its tag uses the same renders.
func (s *davStream) members(ctx context.Context, st *store.Store, wantTag, emit bool) (string, error) {
	q := s.request
	count := 0
	emitMember := func(href string, env vcard.ResourceEnvelope) error {
		count++
		if q.limit != 0 && count > q.limit {
			return errResultLimit
		}
		return s.liveMember(href, env)
	}
	unfiltered := q.filter == nil || len(q.filter.children) == 0
	metadataOnly := q.hrefOnly || q.namesOnly || q.props != nil &&
		!slices.Contains(q.props, GetETagProperty) && !slices.Contains(q.props, AddressDataProperty)
	missing := func(href string) error {
		if q.report {
			return s.response(href, nil, "", true)
		}
		return nil
	}
	if !wantTag && emit && unfiltered && metadataOnly {
		return "", st.VisitCardDAVExportUIDs(ctx, q.uids, func(uid string, visible bool) error {
			if !visible {
				return missing(cardPath(uid))
			}
			return emitMember(cardPath(uid), vcard.ResourceEnvelope{})
		})
	}
	digest := sha256.New()
	err := st.VisitCardDAVExports(ctx, q.uids, func(uid string, snap *store.PersonVCardSnapshot) error {
		href := cardPath(uid)
		if snap == nil {
			return missing(href)
		}
		env, err := localCard(snap)
		if err != nil {
			return err
		}
		if wantTag {
			// Collection visits are in bytewise canonical UID order.
			_, _ = fmt.Fprintf(digest, "%d:%s%d:%s", len(href), href, len(env.ETag), env.ETag)
		}
		if !emit || !q.filter.matches(env) {
			return nil
		}
		return emitMember(href, env)
	})
	if !wantTag || err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func (s *davStream) liveMember(href string, env vcard.ResourceEnvelope) error {
	q := s.request
	if q.fields != nil {
		var err error
		env.StoredBody, err = q.addressData(env)
		if err != nil {
			return err
		}
	}
	return s.response(href, &env, "", false)
}

type davElement struct {
	XMLName  xml.Name     `xml:","`
	Attrs    []xml.Attr   `xml:",any,attr"`
	Text     string       `xml:",chardata"`
	Children []davElement `xml:",any"`
}

func element(name PropertyName, children ...davElement) davElement {
	return davElement{XMLName: xml.Name{Space: name.Namespace, Local: name.Local}, Children: children}
}
func value(name PropertyName, text string) davElement {
	e := element(name)
	e.Text = text
	return e
}
func (s *davStream) start() error {
	if s.started {
		return nil
	}
	s.started = true
	s.w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	s.w.WriteHeader(http.StatusMultiStatus)
	if err := s.enc.EncodeToken(xml.StartElement{Name: xml.Name{Space: davNamespace, Local: "multistatus"}}); err != nil {
		return fmt.Errorf("start DAV multistatus: %w", err)
	}
	return nil
}
func (s *davStream) emit(e davElement) error {
	if err := s.start(); err != nil {
		return err
	}
	if err := s.enc.Encode(e); err != nil {
		return fmt.Errorf("encode DAV response: %w", err)
	}
	return nil
}
func (s *davStream) response(path string, env *vcard.ResourceEnvelope, tag string, missing bool) error {
	parts := []davElement{value(dav("href"), path)}
	if missing {
		return s.emit(element(dav("response"), parts[0], value(dav("status"), "HTTP/1.1 404 Not Found")))
	}
	if s.request.hrefOnly {
		return s.emit(element(dav("response"), parts[0], value(dav("status"), "HTTP/1.1 200 OK")))
	}
	names := s.request.props
	if names == nil {
		names = []PropertyName{ResourceTypeProperty, DisplayNameProperty, CurrentUserPrincipalProperty, CurrentUserPrivilegesProperty}
		if path == principalPath {
			names = append(names, AddressbookHomeSetProperty)
		}
		if path == peoplePath {
			names = append(names, ctagProperty, SupportedReportSetProperty, SupportedAddressDataProperty)
			if s.request.namesOnly {
				names = append(names, SyncTokenProperty)
			}
		}
		if env != nil {
			names = append(names, GetETagProperty, dav("getcontenttype"))
		}
		defaults := names
		for _, name := range s.request.include {
			if !slices.Contains(defaults, name) {
				names = append(names, name)
			}
		}
	}
	var found, unknown []davElement
	for _, name := range names {
		prop, ok := davProperty(name, path, env, tag, s.token)
		if !ok {
			prop = element(name)
			if name.Namespace == "" {
				// Cancel the default DAV namespace inherited from prop.
				prop.Attrs = []xml.Attr{{Name: xml.Name{Local: "xmlns"}}}
			}
			unknown = append(unknown, prop)
			continue
		}
		if s.request.namesOnly {
			prop = element(name)
		}
		found = append(found, prop)
	}
	if len(found) > 0 || len(unknown) == 0 {
		parts = append(parts, element(dav("propstat"), element(dav("prop"), found...), value(dav("status"), "HTTP/1.1 200 OK")))
	}
	if len(unknown) > 0 {
		parts = append(parts, element(dav("propstat"), element(dav("prop"), unknown...), value(dav("status"), "HTTP/1.1 404 Not Found")))
	}
	return s.emit(element(dav("response"), parts...))
}

func davProperty(name PropertyName, path string, env *vcard.ResourceEnvelope, tag, token string) (davElement, bool) {
	switch name {
	case CurrentUserPrincipalProperty:
		return element(name, value(dav("href"), principalPath)), true
	case AddressbookHomeSetProperty:
		return element(name, value(dav("href"), homePath)), path == principalPath
	case DisplayNameProperty:
		label := map[string]string{davRoot: "msgvault", principalPath: "Owner", homePath: "Address books", peoplePath: "People"}[path]
		if label == "" {
			label = strings.TrimPrefix(path, peoplePath)
		}
		return value(name, label), true
	case CurrentUserPrivilegesProperty:
		return element(name, element(dav("privilege"), element(dav("read")))), true
	case ResourceTypeProperty:
		var types []davElement
		if env == nil {
			types = append(types, element(dav("collection")))
		}
		if path == principalPath {
			types = append(types, element(dav("principal")))
		}
		if path == peoplePath {
			types = append(types, element(card("addressbook")))
		}
		return element(name, types...), true
	case SupportedReportSetProperty:
		report := func(kind PropertyName) davElement {
			return element(dav("supported-report"), element(dav("report"), element(kind)))
		}
		return element(name, report(card("addressbook-query")), report(card("addressbook-multiget")), report(dav("sync-collection"))), path == peoplePath
	case SupportedAddressDataProperty:
		data := element(card("address-data-type"))
		data.Attrs = []xml.Attr{{Name: xml.Name{Local: "content-type"}, Value: "text/vcard"}, {Name: xml.Name{Local: "version"}, Value: "3.0"}}
		return element(name, data), path == peoplePath
	case SyncTokenProperty:
		return value(name, token), path == peoplePath
	case ctagProperty:
		return value(name, tag), path == peoplePath
	case GetETagProperty:
		if env != nil {
			return value(name, env.ETag), true
		}
	case AddressDataProperty:
		if env != nil {
			return value(name, string(env.StoredBody)), true
		}
	case dav("getcontenttype"):
		return value(name, "text/vcard; charset=utf-8"), env != nil
	}
	return davElement{}, false
}
