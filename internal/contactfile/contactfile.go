// Package contactfile reads local contact exports without provider access.
package contactfile

import (
	"bytes"
	"cmp"
	"context"
	"encoding/csv"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"go.kenn.io/msgvault/internal/fbmessenger"
	"go.kenn.io/msgvault/internal/linkedin"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textutil"
	"go.kenn.io/msgvault/internal/vcard"
)

const (
	MaxImportBytes   = 10 << 20
	MaxImportEntries = 5000
)

var (
	ErrTooLarge       = errors.New("contact file exceeds 10 MiB")
	ErrTooManyEntries = errors.New("contact file exceeds 5,000 named entries")
	ErrNoCards        = errors.New("missing BEGIN:VCARD")
	ErrNoEntries      = errors.New("no named contacts in file")
)

type reader struct {
	store.PersonImportInput

	named int
}

func Parse(ctx context.Context, format string, r io.Reader) (store.PersonImportInput, error) {
	var empty store.PersonImportInput
	data, err := io.ReadAll(io.LimitReader(r, MaxImportBytes+1))
	if err != nil {
		return empty, err
	}
	if len(data) > MaxImportBytes {
		return empty, ErrTooLarge
	}
	var f reader
	f.Format = format
	f.ContentSHA256 = vcard.ContentHash(data)
	data = bytes.TrimPrefix(data, []byte("\ufeff"))
	if (format == "google_csv" || format == "linkedin_csv") && !utf8.Valid(data) {
		data = []byte(textutil.EnsureUTF8(string(data)))
	}
	switch format {
	case "vcard":
		err = f.cards(data)
	case "linkedin_csv":
		err = linkedin.ReadConnections(ctx, bytes.NewReader(data), f.connection)
	case "google_csv":
		err = f.google(data)
	case "facebook_json":
		err = f.facebook(data)
	default:
		return empty, errors.New("unknown contact file format")
	}
	if err != nil {
		return empty, err
	}
	if f.named == 0 {
		return empty, ErrNoEntries
	}
	return f.PersonImportInput, nil
}

func addName(e *store.PersonImportEntryInput, value string) {
	e.Details = append(e.Details, vcard.CardDetail{Kind: vcard.DetailFullName, Value: strings.TrimSpace(value)})
}

func (f *reader) add(e store.PersonImportEntryInput) error {
	e.Ordinal = len(f.Entries) + 1
	if e.Skip == "" && e.Name() == "" {
		e.Skip = "no_name"
	}
	if e.Skip == "" {
		f.named++
		if f.named > MaxImportEntries {
			return ErrTooManyEntries
		}
	}
	f.Entries = append(f.Entries, e)
	return nil
}

// splitCards cuts only at unindented BEGIN and END lines, so a card missing
// one is read alone and a folded property never starts a card.
func splitCards(data []byte) (segments [][]byte, begun bool) {
	start, offset := 0, 0
	for line := range bytes.Lines(data) {
		cut := offset
		offset += len(line)
		switch text := bytes.TrimRight(line, "\r\n"); {
		case bytes.EqualFold(text, []byte("END:VCARD")):
			cut = offset
		case bytes.EqualFold(text, []byte("BEGIN:VCARD")):
			begun = true
		default:
			continue
		}
		segments = append(segments, data[start:cut])
		start = cut
	}
	return append(segments, data[start:]), begun
}

func (f *reader) cards(data []byte) error {
	segments, begun := splitCards(data)
	if !begun {
		return ErrNoCards
	}
	for _, segment := range segments {
		if err := f.card(segment); err != nil {
			return err
		}
	}
	return nil
}

func (f *reader) card(data []byte) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	doc, err := vcard.Decode(bytes.NewReader(data))
	bad := store.PersonImportEntryInput{Skip: "unreadable"}
	if err != nil || len(doc.Cards) != 1 {
		return f.add(bad)
	}
	card := doc.Cards[0]
	version, err := card.Version()
	if err != nil {
		return f.add(bad)
	}
	envelope := vcard.ResourceEnvelope{PropertyTree: card.PropertyTree(), RenderMetadata: vcard.RenderMetadata{StoredVersion: version}}
	group, err := envelope.IsGroup()
	if err != nil {
		return f.add(bad)
	}
	if group {
		return f.add(store.PersonImportEntryInput{Skip: "group_card"})
	}
	details, unread, err := vcard.ReadCardDetails(version, envelope.PropertyTree)
	if err != nil {
		return f.add(bad)
	}
	e := store.PersonImportEntryInput{Details: details}
	f.cardOmissions(unread)
	if e.Name() == "" {
		addName(&e, card.StructuredName())
	}
	return f.add(e)
}

const nameKind = "name"

var cardKinds = map[string]string{
	"BDAY": "birthday", "ANNIVERSARY": "anniversary", "X-ANNIVERSARY": "anniversary",
	"X-ABDATE": "date", "DEATHDATE": "date of death", "NICKNAME": "nickname",
	"URL": "website", "IMPP": "chat address", "SOCIALPROFILE": "social profile",
	"X-SOCIALPROFILE": "social profile", "PHOTO": "photo", "CATEGORIES": "category",
	"RELATED": "related person", "X-ABRELATEDNAMES": "related person",
	"TITLE": "job title", "ROLE": "role", "ORG": "department",
	"EMAIL": "email", "TEL": "phone", "ADR": "address", "NOTE": "note",
	"X-PHONETIC-FIRST-NAME": nameKind, "X-PHONETIC-MIDDLE-NAME": nameKind, "X-PHONETIC-LAST-NAME": nameKind,
	"FN": nameKind, "X-ABLABEL": "label", "GENDER": "gender",
	"PRONOUNS": "pronouns", "LANG": "language", "TZ": "time zone", "GEO": "location",
}

func (f *reader) cardOmissions(unread []vcard.UnreadDetail) {
	for _, d := range unread {
		switch d.Property {
		case "PRODID", "UID", "REV", "X-ABUID", "SOURCE", "CLIENTPIDMAP", "KIND", "SORT-STRING", "X-ABSHOWAS", "X-ABADR", "CREATED",
			"X-SHARED-PHOTO-DISPLAY-PREF":
			continue
		case "X-ABLABEL":
			// Only a failed label on a readable point is a separate loss.
			if d.Reason != vcard.UnreadMetadata {
				continue
			}
		case "ORG":
			if d.Reason == vcard.UnreadValue {
				f.omit("job", d.Reason)
				continue
			}
		}
		if strings.HasPrefix(d.Property, "X-ADDRESSBOOKSERVER") || strings.HasPrefix(d.Property, "X-IMAGE") {
			continue
		}
		f.omit(cmp.Or(cardKinds[d.Property], "other"), d.Reason)
	}
}

func (f *reader) omit(kind string, reason vcard.UnreadReason) {
	f.Unread = append(f.Unread, vcard.UnreadDetail{Property: kind, Reason: reason})
}

func (f *reader) job(e *store.PersonImportEntryInput, org, title string) {
	if org != "" {
		e.Details = append(e.Details, vcard.CardDetail{Kind: vcard.DetailJob, Job: &vcard.Job{Organization: org, Title: title}})
	} else if title != "" {
		f.omit("job title", vcard.UnreadUnsupported)
	}
}

func (f *reader) connection(row map[string]string) error {
	var e store.PersonImportEntryInput
	addName(&e, row["first name"]+" "+row["last name"])
	f.job(&e, row["company"], row["position"])
	if email := row["email address"]; email != "" {
		e.Details = append(e.Details, vcard.CardDetail{Kind: vcard.DetailEmail, Value: email})
	}
	profile, err := linkedin.ProfileURL(row["url"])
	if err == nil {
		e.LinkedInURL = profile
	}
	for k, v := range row {
		switch k {
		case "first name", "last name", "company", "position", "email address":
		case "url":
			if e.LinkedInURL == "" && v != "" {
				f.omit("social profile", vcard.UnreadValue)
			}
		default:
			if v != "" {
				f.omit(cmp.Or(csvKinds[k], "other"), vcard.UnreadUnsupported)
			}
		}
	}
	return f.add(e)
}

var googleAddressFields = []string{"po box", "extended address", "street", "city", "region", "postal code", "country", "formatted"}

func setGoogleLabel(d *vcard.CardDetail, label string) {
	text, preferred := strings.CutPrefix(label, "* ")
	if preferred {
		d.Pref = new(1)
	}
	switch token := strings.ToLower(text); token {
	case "work", "home", "cell", "voice", "fax", "pager", "internet", "other":
		d.Types = []string{token}
	case "mobile":
		d.Types = []string{"cell"}
	default:
		d.Label = text
	}
}

// Consume all columns for this address together, preserving empty slots
// so that the nth component always belongs to the nth formatted address.
func googleAddresses(row map[string]string, prefix, label string) []vcard.CardDetail {
	var details []vcard.CardDetail
	for i, field := range googleAddressFields {
		key := prefix + " - " + field
		for j, part := range strings.Split(" "+row[key]+" ", " ::: ") {
			if j == len(details) {
				details = append(details, vcard.CardDetail{Kind: vcard.DetailAddress, Address: &vcard.PostalAddress{}})
			}
			if field == "formatted" {
				details[j].Value = strings.TrimSpace(part)
			} else {
				details[j].Address[i] = strings.TrimSpace(part)
			}
		}
		delete(row, key)
	}
	for i := range details {
		d := &details[i]
		if *d.Address == (vcard.PostalAddress{}) {
			d.Address[2] = d.Value
		} else if d.Value == "" {
			d.Value = d.Address.String()
		}
		setGoogleLabel(d, label)
	}
	return slices.DeleteFunc(details, func(d vcard.CardDetail) bool { return d.Value == "" })
}

func googleColumn(prefix string) (kind string, numbered bool) {
	i := strings.LastIndexByte(prefix, ' ')
	if i > 0 && i+1 < len(prefix) && strings.Trim(prefix[i+1:], "0123456789") == "" {
		return prefix[:i], true
	}
	return prefix, false
}

func googleHeader(h string) bool {
	prefix, field, _ := strings.Cut(h, " - ")
	_, numbered := googleColumn(prefix)
	return h == "labels" || h == "group membership" || numbered && field != ""
}

var csvKinds = map[string]string{
	"website": "website", "relation": "related person", "date": "date", "event": "date",
	"custom field": "custom field", "im": "chat address", "photo": "photo",
	"labels": "category", "group membership": "category", "nickname": "nickname",
	"birthday": "birthday", "anniversary": "anniversary", "organization department": "department",
	"organization": "job", "organization location": "location", "connected on": "date",
	"gender": "gender", "language": "language", "location": "location",
	"name prefix": nameKind, "name suffix": nameKind,
	"phonetic first name": nameKind, "phonetic middle name": nameKind, "phonetic last name": nameKind,
	"yomi name": nameKind, "given name yomi": nameKind, "additional name yomi": nameKind, "family name yomi": nameKind,
}

func (f *reader) google(data []byte) error {
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1
	headers, err := r.Read()
	if errors.Is(err, io.EOF) {
		return ErrNoEntries
	}
	if err != nil {
		return err
	}
	for i, h := range headers {
		headers[i] = strings.ToLower(strings.TrimSpace(h))
	}
	if !slices.ContainsFunc(headers, googleHeader) {
		return errors.New("this isn't a Google Contacts CSV: choose a Google CSV export with numbered columns, Labels or Group Membership")
	}
	for {
		values, err := r.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(values) > len(headers) {
			return errors.New("too many Google CSV fields")
		}
		row := map[string]string{}
		for i, v := range values {
			row[headers[i]] = cmp.Or(strings.TrimSpace(v), row[headers[i]])
		}
		var e store.PersonImportEntryInput
		org := cmp.Or(row["organization name"], row["organization 1 - name"])
		title := cmp.Or(row["organization title"], row["organization 1 - title"])
		f.job(&e, org, title)
		if note := row["notes"]; note != "" {
			e.Details = append(e.Details, vcard.CardDetail{Kind: vcard.DetailNote, Value: note})
		}
		names := []string{cmp.Or(row["first name"], row["given name"]), cmp.Or(row["middle name"], row["additional name"]), cmp.Or(row["last name"], row["family name"])}
		addName(&e, cmp.Or(row["name"], strings.Join(slices.DeleteFunc(names, func(s string) bool { return s == "" }), " "), row["nickname"], org))
		for i, raw := range values {
			h := headers[i]
			if row[h] == "" || (h == "nickname" && e.Name() == row[h]) {
				continue
			}
			switch h {
			case "name", "first name", "given name", "middle name", "additional name", "last name", "family name", "organization name", "organization 1 - name", "organization title", "organization 1 - title", "notes":
				continue
			}
			prefix, field, _ := strings.Cut(h, " - ")
			kind, _ := googleColumn(prefix)
			if field == "type" || field == "label" ||
				(kind == "im" && field == "service") || (kind == "organization" && field == "symbol") {
				continue
			}
			if kind == "organization" && (field == "department" || field == "location") {
				kind += " " + field
			}
			label := cmp.Or(row[prefix+" - label"], row[prefix+" - type"])
			if kind == "address" && slices.Contains(googleAddressFields, field) {
				e.Details = append(e.Details, googleAddresses(row, prefix, label)...)
				continue
			}
			for val := range strings.SplitSeq(raw, " ::: ") {
				value := strings.TrimSpace(val)
				if value == "" {
					continue
				}
				d := vcard.CardDetail{Value: value}
				switch {
				case (kind == "e-mail" || kind == "email") && field == "value":
					d.Kind = vcard.DetailEmail
				case kind == "phone" && field == "value":
					d.Kind = vcard.DetailPhone
				default:
					f.omit(cmp.Or(csvKinds[kind], "other"), vcard.UnreadUnsupported)
					continue
				}
				setGoogleLabel(&d, label)
				e.Details = append(e.Details, d)
			}
		}
		if err := f.add(e); err != nil {
			return err
		}
	}
}

// facebookFriends reads each element alone, so a bad one skips only itself.
// The value is a friend list when at least one element has a name.
func facebookFriends(data jsontext.Value) (entries []store.PersonImportEntryInput, ok bool) {
	var values []jsontext.Value
	if json.Unmarshal(data, &values) != nil {
		return nil, false
	}
	for _, value := range values {
		var friend struct {
			Name *string `json:"name"`
		}
		var e store.PersonImportEntryInput
		var name string
		if json.Unmarshal(value, &friend) != nil {
			e.Skip = "unreadable"
		} else if friend.Name != nil {
			name, ok = fbmessenger.DecodeMojibake(*friend.Name), true
		}
		addName(&e, name)
		entries = append(entries, e)
	}
	return entries, ok
}

func (f *reader) facebook(data []byte) error {
	var root map[string]jsontext.Value
	if err := json.Unmarshal(data, &root); err != nil {
		return errors.New("invalid Facebook JSON")
	}
	for _, k := range append([]string{"friends_v2", "friends"}, slices.Sorted(maps.Keys(root))...) {
		friends, ok := facebookFriends(root[k])
		if !ok {
			continue
		}
		for _, e := range friends {
			if err := f.add(e); err != nil {
				return err
			}
		}
		return nil
	}
	return ErrNoEntries
}
