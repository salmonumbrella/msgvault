package vcard

import (
	"cmp"
	"slices"
	"strings"
)

// FileContact holds the details read from one exported card.
type FileContact struct {
	Name, UID, Org, Title, Note string
	Emails, Phones              []FilePoint
	Addresses                   []string
	Omitted                     map[string]int
	Group                       bool
}

type FilePoint struct {
	Value, Type string
}

func ParseFileContact(data []byte) (FileContact, error) {
	var c FileContact
	e, err := ParseResourceEnvelope(data)
	if err != nil {
		return c, err
	}
	c.Group, err = e.IsGroup()
	if err != nil || c.Group {
		return c, err
	}
	c.Omitted = map[string]int{}
	var card Card
	for _, o := range e.PropertyTree {
		card.Properties = append(card.Properties, o.Property)
		if err := c.property(e.RenderMetadata.StoredVersion, o.Property); err != nil {
			return c, err
		}
	}
	if c.Name == "" {
		c.Name = card.StructuredName()
	}
	return c, nil
}

func (e *FileContact) property(v Version, p Property) error {
	const telephone = "TEL"
	name := strings.ToUpper(p.Name)
	switch name {
	case "VERSION", "N":
		return nil
	case "FN":
		value, err := FullNameValue(v, p)
		e.Name = cmp.Or(e.Name, strings.TrimSpace(value))
		return err
	case "EMAIL", telephone, "ORG", "ADR", "TITLE", "NOTE", "UID", "CATEGORIES", "NICKNAME":
	default:
		e.Omitted[name]++
		return nil
	}
	raw, err := DecodeLegacyRawValue(p)
	if err != nil {
		return err
	}
	p.RawValue = raw
	switch name {
	case "CATEGORIES", "NICKNAME":
		values, err := SplitTextList(raw)
		if err != nil {
			return err
		}
		for _, value := range values {
			if strings.TrimSpace(value) != "" {
				e.Omitted[name]++
			}
		}
	case "EMAIL", telephone:
		value, uri, err := ContactPointValue(v, p)
		if err != nil {
			return err
		}
		if len(TelephoneParameters(uri)) != 0 {
			value = uri
		}
		c := FilePoint{Value: value}
		for _, param := range p.ParametersNamed("TYPE") {
			if len(param.Values) > 0 {
				c.Type = strings.ToLower(param.Values[0].Decoded)
				break
			}
		}
		if name == "EMAIL" {
			e.Emails = append(e.Emails, c)
		} else {
			e.Phones = append(e.Phones, c)
		}
	case "ORG", "ADR":
		parts, err := SplitStructuredText(raw)
		if err != nil {
			return err
		}
		if name == "ORG" {
			e.keepFirst(name, &e.Org, strings.TrimSpace(parts[0]))
			for _, part := range parts[1:] {
				if strings.TrimSpace(part) != "" {
					e.Omitted[name]++
				}
			}
		} else {
			address := strings.Join(slices.DeleteFunc(parts, func(s string) bool { return strings.TrimSpace(s) == "" }), ", ")
			if address != "" && !slices.Contains(e.Addresses, address) {
				e.Addresses = append(e.Addresses, address)
			}
		}
	default:
		value, err := UnescapeText(raw)
		if err != nil {
			return err
		}
		value = strings.TrimSpace(value)
		switch name {
		case "TITLE":
			e.keepFirst(name, &e.Title, value)
		case "NOTE":
			e.keepFirst(name, &e.Note, value)
		case "UID":
			if value != "" {
				e.UID = value
			}
		}
	}
	return nil
}

func (e *FileContact) keepFirst(kind string, kept *string, value string) {
	if *kept == "" {
		*kept = value
	} else if value != "" && value != *kept {
		e.Omitted[kind]++
	}
}
