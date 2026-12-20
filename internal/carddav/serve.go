package carddav

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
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

func localCard(snap *store.PersonVCardSnapshot) ([]byte, error) {
	env, err := freshEnvelope(snap, cardPath(snap.Profile.Person.VCardUID), "carddav:local", vcard.Version30)
	return env.StoredBody, err
}

// ReviewExport never borrows a provider's approval, book, or resource envelope.
func ReviewExport(ctx context.Context, st *store.Store, id int64, enable bool, token string) (ExportPreview, error) {
	var preview ExportPreview
	err := st.ReviewCardDAVExport(ctx, id, enable, func(snap *store.PersonVCardSnapshot, revision int64) error {
		body, err := localCard(snap)
		if err != nil {
			return err
		}
		if err := checkPublicationPreviewSize(body); err != nil {
			return err
		}
		fence := store.CardDAVReviewArtifactFence{Kind: "local-export", PersonID: id, Href: cardPath(snap.Profile.Person.VCardUID), PersonFingerprint: snap.Fingerprint, InferenceRevision: revision, BodySHA256: store.CardDAVBodySHA256(body)}
		preview = ExportPreview{VCard: string(body), ApprovalToken: store.CardDAVReviewToken(fence)}
		if enable && (token != "" || revision > 0) && token != preview.ApprovalToken {
			return store.ErrCardDAVReviewStale
		}
		return nil
	})
	return preview, err
}

func ServeDAV(w http.ResponseWriter, r *http.Request, st *store.Store, origin *url.URL) {
	path := r.URL.EscapedPath()
	uid, member := memberUID(path)
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("DAV", "1, addressbook")
		w.Header().Set("Allow", "OPTIONS, PROPFIND, REPORT, GET, HEAD")
		w.WriteHeader(http.StatusOK)
		return
	case http.MethodGet, http.MethodHead:
		if !member {
			http.NotFound(w, r)
			return
		}
		err := st.VisitCardDAVExports(r.Context(), []string{uid}, func(_ string, snap *store.PersonVCardSnapshot) error {
			if snap == nil {
				http.NotFound(w, r)
				return nil
			}
			body, err := localCard(snap)
			if err != nil {
				return err
			}
			w.Header().Set("ETag", vcard.ETagForBody(body))
			w.Header().Set("Content-Type", "text/vcard; charset=utf-8")
			http.ServeContent(w, r, "contact.vcf", time.Time{}, bytes.NewReader(body))
			return nil
		})
		if err != nil {
			http.Error(w, "Card unavailable", 500)
		}
		return
	case "PROPFIND", "REPORT":
	default:
		http.Error(w, "Read only", 403)
		return
	}
	report := r.Method == "REPORT"
	if !member && path != davRoot && path != principalPath && path != homePath && path != peoplePath || report && path != peoplePath {
		http.NotFound(w, r)
		return
	}
	depth := r.Header.Get("Depth")
	if depth != "" && depth != "0" && depth != "1" {
		http.Error(w, "Expected Depth 0 or 1", 403)
		return
	}
	q, err := parseDAVRequest(r.Body, report, origin)
	if err != nil {
		status := 400
		if errors.Is(err, ErrXMLLimit) {
			status = 413
		}
		http.Error(w, "Invalid or unsupported DAV request", status)
		return
	}
	if member {
		q.uids = []string{uid}
	}
	ctx, release, err := st.BeginReadSnapshotContext(r.Context())
	if err != nil {
		http.Error(w, "Book unavailable", 500)
		return
	}
	defer release()
	stream := davStream{w: w, enc: xml.NewEncoder(w), request: q}
	err = stream.respond(ctx, st, path, report, depth == "1")
	if err != nil {
		if stream.started {
			panic(http.ErrAbortHandler)
		}
		http.Error(w, "Book unavailable", 500)
	} else if !stream.started {
		http.NotFound(w, r)
	}
}

type davStream struct {
	w       http.ResponseWriter
	enc     *xml.Encoder
	started bool
	request davRequest
}

func (s *davStream) respond(ctx context.Context, st *store.Store, path string, report, children bool) error {
	q := s.request
	if !report && q.uids == nil {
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
			if p == peoplePath && !q.namesOnly && (q.props == nil || slices.Contains(q.props, ctagProperty)) {
				var err error
				tag, err = bookTag(ctx, st)
				if err != nil {
					return err
				}
			}
			if err := s.response(p, nil, tag, false); err != nil {
				return err
			}
		}
	}
	if report || q.uids != nil || children && path == peoplePath {
		count := 0
		err := st.VisitCardDAVExports(ctx, q.uids, func(uid string, snap *store.PersonVCardSnapshot) error {
			if snap == nil {
				if report {
					return s.response(cardPath(uid), nil, "", true)
				}
				return nil
			}
			body, err := localCard(snap)
			if err != nil {
				return err
			}
			match, err := q.filter.matches(body)
			if err != nil || !match {
				return err
			}
			count++
			if q.limit != 0 && count > q.limit {
				return errResultLimit
			}
			return s.response(cardPath(uid), body, "", false)
		})
		if errors.Is(err, errResultLimit) {
			if err := s.emit(element(dav("response"), value(dav("href"), peoplePath), value(dav("status"), "HTTP/1.1 507 Insufficient Storage"), element(dav("error"), element(dav("number-of-matches-within-limits"))))); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	if !s.started && !report {
		return nil
	}
	if err := s.start(); err != nil {
		return err
	}
	if err := s.enc.EncodeToken(xml.EndElement{Name: xml.Name{Space: davNamespace, Local: "multistatus"}}); err != nil {
		return err
	}
	return s.enc.Flush()
}

var errResultLimit = errors.New("query result limit reached")

func bookTag(ctx context.Context, st *store.Store) (string, error) {
	var pairs []string
	err := st.VisitCardDAVExports(ctx, nil, func(uid string, snap *store.PersonVCardSnapshot) error {
		body, err := localCard(snap)
		if err != nil {
			return err
		}
		href, etag := cardPath(uid), vcard.ETagForBody(body)
		pairs = append(pairs, fmt.Sprintf("%d:%s%d:%s", len(href), href, len(etag), etag))
		return nil
	})
	sort.Strings(pairs)
	return vcard.ContentHash([]byte(strings.Join(pairs, ""))), err
}

type davElement struct {
	XMLName  xml.Name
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
	return s.enc.EncodeToken(xml.StartElement{Name: xml.Name{Space: davNamespace, Local: "multistatus"}})
}
func (s *davStream) emit(e davElement) error {
	if err := s.start(); err != nil {
		return err
	}
	return s.enc.Encode(e)
}
func (s *davStream) response(path string, body []byte, tag string, missing bool) error {
	parts := []davElement{value(dav("href"), path)}
	if missing {
		return s.emit(element(dav("response"), parts[0], value(dav("status"), "HTTP/1.1 404 Not Found")))
	}
	names := s.request.props
	if names == nil {
		names = []PropertyName{ResourceTypeProperty, DisplayNameProperty, CurrentUserPrincipalProperty, CurrentUserPrivilegesProperty}
		if path == principalPath {
			names = append(names, AddressbookHomeSetProperty)
		}
		if path == peoplePath {
			names = append(names, ctagProperty, SupportedReportSetProperty, SupportedAddressDataProperty)
		}
		if body != nil {
			names = append(names, GetETagProperty)
		}
	}
	var found, unknown []davElement
	for _, name := range names {
		prop, ok := davProperty(name, path, body, tag)
		if !ok {
			unknown = append(unknown, element(name))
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

func davProperty(name PropertyName, path string, body []byte, tag string) (davElement, bool) {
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
		if body == nil {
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
		report := func(local string) davElement {
			return element(dav("supported-report"), element(dav("report"), element(card(local))))
		}
		return element(name, report("addressbook-query"), report("addressbook-multiget")), path == peoplePath
	case SupportedAddressDataProperty:
		data := element(card("address-data-type"))
		data.Attrs = []xml.Attr{{Name: xml.Name{Local: "content-type"}, Value: "text/vcard"}, {Name: xml.Name{Local: "version"}, Value: "3.0"}}
		return element(name, data), path == peoplePath
	case ctagProperty:
		return value(name, tag), path == peoplePath
	case GetETagProperty:
		return value(name, vcard.ETagForBody(body)), body != nil
	case AddressDataProperty:
		return value(name, string(body)), body != nil
	case dav("getcontenttype"):
		return value(name, "text/vcard; charset=utf-8"), body != nil
	}
	return davElement{}, false
}
