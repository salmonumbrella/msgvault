package vcard

import "strings"

type DetailKind string

const DetailAddress DetailKind = "address"

type CardDetail struct {
	Kind       DetailKind
	Occurrence PropertyOccurrence
	Address    *PostalAddress
}

type UnreadReason string

const UnreadValue UnreadReason = "value"

type UnreadDetail struct {
	Property string
	Reason   UnreadReason
}

type PostalAddress struct {
	Parts                             [7]string // ADR order, from post office box to country
	Label, Geo, Timezone, CountryCode string
	ExtendedComponents                string
}

func (a PostalAddress) Same(b PostalAddress) bool {
	left, right := strings.TrimSpace(a.CountryCode), strings.TrimSpace(b.CountryCode)
	if left != "" && right != "" && !strings.EqualFold(left, right) {
		return false
	}
	for i := range a.Parts {
		a.Parts[i] = strings.TrimSpace(a.Parts[i])
		b.Parts[i] = strings.TrimSpace(b.Parts[i])
	}
	a.ExtendedComponents = strings.TrimRight(a.ExtendedComponents, ";")
	b.ExtendedComponents = strings.TrimRight(b.ExtendedComponents, ";")
	if a.Parts != b.Parts || a.ExtendedComponents != b.ExtendedComponents {
		return false
	}
	if a.Parts != [7]string{} || a.ExtendedComponents != "" {
		return true
	}
	return strings.TrimSpace(a.Label) == strings.TrimSpace(b.Label) && strings.TrimSpace(a.Geo) == strings.TrimSpace(b.Geo)
}

func (p Property) JoinedParameter(name string) string {
	var values []string
	for _, parameter := range p.ParametersNamed(name) {
		for _, value := range parameter.Values {
			values = append(values, value.Decoded)
		}
	}
	return strings.Join(values, ",")
}

func ReadCardDetails(version Version, tree []PropertyOccurrence) (details []CardDetail, unread []UnreadDetail, err error) {
	for _, occurrence := range tree {
		p := occurrence.Property
		if !strings.EqualFold(p.Name, "ADR") {
			continue
		}
		raw, err := decodeLegacyRawText(version, p)
		parts, splitErr := SplitStructuredText(raw)
		address := PostalAddress{Label: p.JoinedParameter("LABEL"), Geo: p.JoinedParameter("GEO"), Timezone: p.JoinedParameter("TZ"), CountryCode: p.JoinedParameter("CC")}
		copy(address.Parts[:], parts)
		if len(parts) > len(address.Parts) {
			clear(parts[:len(address.Parts)])
			if extra := JoinStructuredText(parts); strings.Trim(extra, ";") != "" {
				address.ExtendedComponents = extra
			}
		}
		if !IsURIValue(address.Geo) {
			address.Geo = ""
		}
		if err != nil || splitErr != nil || address.Same(PostalAddress{}) {
			unread = append(unread, UnreadDetail{Property: "ADR", Reason: UnreadValue})
			continue
		}
		if address.Label == "" && p.Group != "" {
			address.Label = groupLabel(version, tree, p.Group)
		}
		details = append(details, CardDetail{Kind: DetailAddress, Occurrence: occurrence, Address: &address})
	}
	return details, unread, nil
}

func groupLabel(version Version, tree []PropertyOccurrence, group string) string {
	for _, o := range tree {
		p := o.Property
		if !strings.EqualFold(p.Group, group) || !strings.EqualFold(p.Name, "X-ABLabel") {
			continue
		}
		raw, err := decodeLegacyRawText(version, p)
		if err != nil {
			continue
		}
		label, err := UnescapeText(raw)
		if err != nil {
			continue
		}
		if strings.HasPrefix(label, "_$!<") && strings.HasSuffix(label, ">!$_") {
			return label[4 : len(label)-4]
		}
		return label
	}
	return ""
}
