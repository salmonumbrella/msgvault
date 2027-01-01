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
	if err := ctx.Err(); err != nil {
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
		err = f.cards(ctx, data)
	case "linkedin_csv":
		err = linkedin.ReadConnections(ctx, bytes.NewReader(data), f.connection)
	case "google_csv":
		err = f.google(ctx, data)
	case "facebook_json":
		err = f.facebook(ctx, data)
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

func (f *reader) cards(ctx context.Context, data []byte) error {
	// Only unindented BEGIN lines delimit resources. A missing END must
	// not swallow a later card or turn a folded property into a new card.
	start := -1
	offset := 0
	for line := range bytes.Lines(data) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if bytes.EqualFold(bytes.TrimRight(line, "\r\n"), []byte("BEGIN:VCARD")) {
			if start >= 0 {
				if err := f.card(data[start:offset]); err != nil {
					return err
				}
			}
			start = offset
		}
		offset += len(line)
	}
	if start < 0 {
		return errors.New("missing BEGIN:VCARD")
	}
	return f.card(data[start:])
}

func (f *reader) card(data []byte) error {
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
	f.Unread = append(f.Unread, unread...)
	if e.Name() == "" {
		addName(&e, card.StructuredName())
	}
	return f.add(e)
}

func (f *reader) omit(kind string, reason vcard.UnreadReason) {
	f.Unread = append(f.Unread, vcard.UnreadDetail{Property: kind, Reason: reason})
}

func (f *reader) job(e *store.PersonImportEntryInput, org, title string) {
	if org != "" {
		e.Details = append(e.Details, vcard.CardDetail{Kind: vcard.DetailJob, Job: &vcard.Job{Organization: org, Title: title}})
	} else if title != "" {
		f.omit("TITLE", vcard.UnreadUnsupported)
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
				f.omit(k, vcard.UnreadValue)
			}
		default:
			if v != "" {
				f.omit(k, vcard.UnreadUnsupported)
			}
		}
	}
	return f.add(e)
}

var googleAddressParts = []string{"po box", "extended address", "street", "city", "region", "postal code", "country"}

func (f *reader) google(ctx context.Context, data []byte) error {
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
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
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
			row[headers[i]] = strings.TrimSpace(v)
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
			if strings.TrimSpace(raw) == "" || (h == "nickname" && e.Name() == row[h]) {
				continue
			}
			switch h {
			case "name", "first name", "given name", "middle name", "additional name", "last name", "family name", "organization name", "organization 1 - name", "organization title", "organization 1 - title", "notes":
				continue
			}
			prefix, field, _ := strings.Cut(h, " - ")
			kind, _, _ := strings.Cut(prefix, " ")
			if kind == "address" && slices.Contains(googleAddressParts, field) {
				// Recent exports can contain only component columns. Prefer
				// a formatted address when both representations are present.
				if row[prefix+" - formatted"] == "" {
					var parts vcard.PostalAddress
					for j, part := range googleAddressParts {
						parts[j] = row[prefix+" - "+part]
					}
					e.Details = append(e.Details, vcard.CardDetail{Kind: vcard.DetailAddress, Address: &parts, Value: parts.String()})
					row[prefix+" - formatted"] = parts.String()
				}
				continue
			}
			if (kind == "e-mail" || kind == "email" || kind == "phone" || kind == "address") && (field == "type" || field == "label") {
				continue
			}
			label := cmp.Or(row[prefix+" - label"], row[prefix+" - type"])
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
				case kind == "address" && field == "formatted":
					d.Kind = vcard.DetailAddress
					d.Address = &vcard.PostalAddress{2: value}
				default:
					f.omit(h, vcard.UnreadUnsupported)
					continue
				}
				if d.Kind != vcard.DetailAddress {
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
				e.Details = append(e.Details, d)
			}
		}
		if err := f.add(e); err != nil {
			return err
		}
	}
}

func (f *reader) facebook(ctx context.Context, data []byte) error {
	var root map[string]jsontext.Value
	if err := json.Unmarshal(data, &root); err != nil {
		return errors.New("invalid Facebook JSON")
	}
	for _, k := range append([]string{"friends_v2", "friends"}, slices.Sorted(maps.Keys(root))...) {
		type friend struct {
			Name *string `json:"name"`
		}
		var friends []friend
		if json.Unmarshal(root[k], &friends) != nil || !slices.ContainsFunc(friends, func(v friend) bool { return v.Name != nil }) {
			continue
		}
		for _, friend := range friends {
			if err := ctx.Err(); err != nil {
				return err
			}
			var name string
			if friend.Name != nil {
				name = fbmessenger.DecodeMojibake(*friend.Name)
			}
			var e store.PersonImportEntryInput
			addName(&e, name)
			if err := f.add(e); err != nil {
				return err
			}
		}
		return nil
	}
	return ErrNoEntries
}
