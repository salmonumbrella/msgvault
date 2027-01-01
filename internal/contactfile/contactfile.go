// Package contactfile reads local contact exports without provider access.
package contactfile

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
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
	data = bytes.TrimPrefix(data, []byte("\ufeff"))
	if (format == "google_csv" || format == "linkedin_csv") && !utf8.Valid(data) {
		data = []byte(textutil.EnsureUTF8(string(data)))
	}
	var f reader
	f.Format = format
	f.Omitted = map[string]int{}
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

func (f *reader) add(e store.PersonImportEntryInput) error {
	e.Ordinal = len(f.Entries) + 1
	e.Person.Name = strings.TrimSpace(e.Person.Name)
	if e.Skip == "" && e.Person.Name == "" {
		e.Skip = "no_name"
	}
	if e.Skip == "" {
		p := &e.Person
		if strings.TrimSpace(p.Org) == "" && p.Title != "" {
			f.Omitted["TITLE"]++
			p.Title = ""
		}
		if e.ExternalKey == "" {
			prefix, _, _ := strings.Cut(f.Format, "_")
			e.ExternalKey = key(prefix, p.Name, p.Org, p.Title, p.Note,
				fmt.Sprintf("%q", e.Addresses), fmt.Sprintf("%q", p.Emails), fmt.Sprintf("%q", p.Phones))
		}
		f.named++
		if f.named > MaxImportEntries {
			return ErrTooManyEntries
		}
	}
	f.Entries = append(f.Entries, e)
	return nil
}

func key(prefix string, fields ...string) string {
	return fmt.Sprintf("%s-sha256:%x", prefix, sha256.Sum256(fmt.Appendf(nil, "%q", fields)))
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
	c, err := vcard.ParseFileContact(data)
	for kind, n := range c.Omitted {
		f.Omitted[kind] += n
	}
	if err != nil {
		return f.add(store.PersonImportEntryInput{Skip: "unreadable"})
	}
	if c.Group {
		return f.add(store.PersonImportEntryInput{Skip: "group_card"})
	}
	p := store.PersonCreateInput{Name: c.Name, Org: c.Org, Title: c.Title, Note: c.Note}
	for _, point := range c.Emails {
		p.Emails = append(p.Emails, store.PersonCreateContact(point))
	}
	for _, point := range c.Phones {
		p.Phones = append(p.Phones, store.PersonCreateContact(point))
	}
	entry := store.PersonImportEntryInput{Person: p, Addresses: c.Addresses}
	if c.UID != "" {
		entry.ExternalKey = "vcard-uid:" + c.UID
	}
	return f.add(entry)
}

func (f *reader) connection(row map[string]string) error {
	first, last := row["first name"], row["last name"]
	p := store.PersonCreateInput{Name: first + " " + last, Org: row["company"], Title: row["position"]}
	if email := row["email address"]; email != "" {
		p.Emails = []store.PersonCreateContact{{Value: email}}
	}
	profile, err := linkedin.ProfileURL(row["url"])
	external := key("linkedin", first, last, p.Org, row["email address"], row["connected on"])
	if err == nil && profile != "" {
		external = "linkedin:" + profile
	} else {
		profile = ""
	}
	for k, v := range row {
		switch k {
		case "first name", "last name", "company", "position", "email address":
		case "url":
			if profile == "" && v != "" {
				f.Omitted[k]++
			}
		default:
			if v != "" {
				f.Omitted[k]++
			}
		}
	}
	return f.add(store.PersonImportEntryInput{Person: p, ExternalKey: external, LinkedInURL: profile})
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
		p := &e.Person
		p.Org = cmp.Or(row["organization name"], row["organization 1 - name"])
		p.Title = cmp.Or(row["organization title"], row["organization 1 - title"])
		p.Note = row["notes"]
		names := []string{cmp.Or(row["first name"], row["given name"]), cmp.Or(row["middle name"], row["additional name"]), cmp.Or(row["last name"], row["family name"])}
		p.Name = cmp.Or(row["name"], strings.Join(slices.DeleteFunc(names, func(s string) bool { return s == "" }), " "), row["nickname"], p.Org)
		for i, raw := range values {
			h := headers[i]
			if strings.TrimSpace(raw) == "" || (h == "nickname" && p.Name == row[h]) {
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
					var parts []string
					for _, part := range googleAddressParts {
						if v := row[prefix+" - "+part]; v != "" {
							parts = append(parts, v)
						}
					}
					value := strings.Join(parts, ", ")
					if !slices.Contains(e.Addresses, value) {
						e.Addresses = append(e.Addresses, value)
					}
				}
				continue
			}
			if (kind == "e-mail" || kind == "email" || kind == "phone" || kind == "address") && (field == "type" || field == "label") {
				continue
			}
			label := strings.ToLower(cmp.Or(row[prefix+" - label"], row[prefix+" - type"]))
			if strings.HasPrefix(label, "* ") {
				label = ""
			}
			for val := range strings.SplitSeq(raw, " ::: ") {
				value := strings.TrimSpace(val)
				if value == "" {
					continue
				}
				c := store.PersonCreateContact{Value: value, Type: label}
				switch {
				case (kind == "e-mail" || kind == "email") && field == "value":
					p.Emails = append(p.Emails, c)
				case kind == "phone" && field == "value":
					p.Phones = append(p.Phones, c)
				case kind == "address" && field == "formatted":
					if !slices.Contains(e.Addresses, value) {
						e.Addresses = append(e.Addresses, value)
					}
				default:
					f.Omitted[h]++
				}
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
			Name      *string `json:"name"`
			Timestamp int64   `json:"timestamp"`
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
			if err := f.add(store.PersonImportEntryInput{Person: store.PersonCreateInput{Name: name}, ExternalKey: key("facebook", name, strconv.FormatInt(friend.Timestamp, 10))}); err != nil {
				return err
			}
		}
		return nil
	}
	return ErrNoEntries
}
