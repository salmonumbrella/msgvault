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
	Parts                [7]string // ADR order, from post office box to country
	Label, Geo, Timezone string
}

func (a PostalAddress) Same(b PostalAddress) bool {
	for i := range a.Parts {
		a.Parts[i] = strings.TrimSpace(a.Parts[i])
		b.Parts[i] = strings.TrimSpace(b.Parts[i])
	}
	return a.Parts == b.Parts && (a.Parts != [7]string{} || strings.TrimSpace(a.Label) == strings.TrimSpace(b.Label))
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
		address := PostalAddress{Label: p.JoinedParameter("LABEL"), Geo: p.JoinedParameter("GEO"), Timezone: p.JoinedParameter("TZ")}
		copy(address.Parts[:], parts)
		if err != nil || splitErr != nil || address.Same(PostalAddress{}) {
			unread = append(unread, UnreadDetail{Property: "ADR", Reason: UnreadValue})
			continue
		}
		details = append(details, CardDetail{Kind: DetailAddress, Occurrence: occurrence, Address: &address})
	}
	return details, unread, nil
}
