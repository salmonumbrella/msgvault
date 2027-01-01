package vcard

import (
	"slices"
	"strconv"
	"strings"
)

type DetailKind string

const (
	DetailFullName DetailKind = "full_name"
	DetailEmail    DetailKind = "email"
	DetailPhone    DetailKind = "phone"
	DetailAddress  DetailKind = "address"
	DetailJob      DetailKind = "job"
	DetailNote     DetailKind = "note"
)

type CardDetail struct {
	Kind       DetailKind
	Occurrence PropertyOccurrence
	Value, URI string
	Types      []string
	Label      string
	Pref       *int
	Address    *PostalAddress
	Job        *Job
}

type PostalAddress [7]string

func (a PostalAddress) String() string {
	return strings.Join(slices.DeleteFunc(a[:], func(s string) bool { return s == "" }), ", ")
}

type Job struct{ Organization, Title string }
type UnreadReason string

const (
	UnreadUnsupported UnreadReason = "unsupported"
	UnreadValue       UnreadReason = "value"
	UnreadMetadata    UnreadReason = "metadata"
)

type UnreadDetail struct {
	Property string
	Reason   UnreadReason
}

// ReadCardDetails decodes properties independently so a bad value cannot hide
// the rest of the contact. Grouped labels may precede or follow their point.
func ReadCardDetails(version Version, tree []PropertyOccurrence) ([]CardDetail, []UnreadDetail, error) {
	const telephone = "TEL"
	var details []CardDetail
	var unread []UnreadDetail
	labels := map[string]int{}
	for i, o := range tree {
		if o.Property.Group != "" && strings.EqualFold(o.Property.Name, "X-ABLabel") {
			labels[strings.ToLower(o.Property.Group)] = i
		}
	}
	used := map[int]bool{}
	var jobs []*Job
	var titles []string
	for _, o := range tree {
		p := o.Property
		name := strings.ToUpper(p.Name)
		if name == "VERSION" || name == "N" || name == "X-ABLABEL" {
			continue
		}
		drop := func(reason UnreadReason) { unread = append(unread, UnreadDetail{name, reason}) }
		d := CardDetail{Occurrence: o}
		raw, err := decodeLegacyRawText(version, p)
		if err != nil || validatePropertyEncoding(p, version) != nil {
			drop(UnreadValue)
			continue
		}
		p.RawValue = raw
		switch name {
		case "FN":
			d.Kind = DetailFullName
			d.Value, err = FullNameValue(version, o.Property)
			if err != nil {
				return nil, nil, err
			}
		case "EMAIL", telephone:
			d.Kind = DetailEmail
			if name == telephone {
				d.Kind = DetailPhone
			}
			d.Value, d.URI, err = ContactPointValue(version, p)
			if err != nil {
				drop(UnreadValue)
				continue
			}
		case "ADR", "ORG":
			parts, e := SplitStructuredText(raw)
			if e != nil {
				drop(UnreadValue)
				continue
			}
			for i := range parts {
				parts[i] = strings.TrimSpace(parts[i])
			}
			if name == "ADR" {
				d.Kind = DetailAddress
				d.Address = &PostalAddress{}
				copy(d.Address[:], parts)
				d.Value = d.Address.String()
				parts = parts[min(len(parts), 7):]
			} else {
				d.Kind = DetailJob
				d.Job = &Job{Organization: parts[0]}
				if d.Job.Organization != "" {
					jobs = append(jobs, d.Job)
				}
				parts = parts[1:]
			}
			for _, part := range parts {
				if part != "" {
					drop(UnreadUnsupported)
				}
			}
		case "TITLE", "NOTE":
			d.Value, err = UnescapeText(raw)
			if err != nil {
				drop(UnreadValue)
				continue
			}
			if name == "TITLE" {
				titles = append(titles, strings.TrimSpace(d.Value))
				continue
			}
			d.Kind = DetailNote
		case "NICKNAME", "CATEGORIES":
			values, e := SplitTextList(raw)
			if e != nil {
				drop(UnreadValue)
				continue
			}
			for _, v := range values {
				if strings.TrimSpace(v) != "" {
					drop(UnreadUnsupported)
				}
			}
			continue
		default:
			drop(UnreadUnsupported)
			continue
		}
		d.Value = strings.TrimSpace(d.Value)
		if d.Value == "" && (d.Kind == DetailFullName || d.Kind == DetailNote || d.Kind == DetailAddress || d.Job != nil && d.Job.Organization == "") {
			continue
		}
		if d.Kind == DetailAddress || d.Kind == DetailPhone || d.Kind == DetailEmail {
			if !d.readParameters(p) {
				drop(UnreadMetadata)
			}
			if i, ok := labels[strings.ToLower(p.Group)]; ok {
				if !d.readLabel(version, tree[i].Property) && !used[i] {
					unread = append(unread, UnreadDetail{"X-ABLABEL", UnreadMetadata})
				}
				used[i] = true
			}
		}
		details = append(details, d)
	}
	for i, title := range titles {
		if i < len(jobs) {
			jobs[i].Title = title
		} else {
			unread = append(unread, UnreadDetail{"TITLE", UnreadUnsupported})
		}
	}
	for i, o := range tree {
		if !used[i] && strings.EqualFold(o.Property.Name, "X-ABLabel") {
			unread = append(unread, UnreadDetail{"X-ABLABEL", UnreadUnsupported})
		}
	}
	return details, unread, nil
}

func (d *CardDetail) readLabel(version Version, label Property) bool {
	value, e := decodeLegacyRawText(version, label)
	text, err := UnescapeText(value)
	if e != nil || err != nil || validatePropertyEncoding(label, version) != nil {
		return false
	}
	d.Label = strings.TrimSuffix(strings.TrimPrefix(text, "_$!<"), ">!$_")
	return true
}

func (d *CardDetail) readParameters(p Property) bool {
	valid := true
	for _, param := range p.ParametersNamed("TYPE") {
		for _, v := range param.Values {
			for token := range strings.SplitSeq(strings.ToLower(v.Decoded), ",") {
				token = strings.TrimSpace(token)
				switch token {
				case "pref":
					d.Pref = new(1)
				case "":
					valid = false
				default:
					d.Types = append(d.Types, token)
				}
			}
		}
	}
	for _, param := range p.ParametersNamed("PREF") {
		for _, v := range param.Values {
			n, err := strconv.Atoi(v.Decoded)
			if err != nil || n < 1 || n > 100 {
				valid = false
				continue
			}
			d.Pref = &n
		}
	}
	return valid
}
