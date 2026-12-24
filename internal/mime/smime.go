package mime

import "encoding/asn1"

// signedContent extracts the MIME entity from CMS SignedData. It makes no
// assertion about the signature or the signer's identity.
func signedContent(data []byte) []byte {
	const (
		signedData = "\x2a\x86\x48\x86\xf7\x0d\x01\x07\x02"
		idData     = "\x2a\x86\x48\x86\xf7\x0d\x01\x07\x01"
	)
	input := cmsFields(data)
	info := input.take(0x30)
	if len(input) != 0 || string(info.take(0x06)) != signedData {
		return nil
	}
	explicit := info.take(0xa0)
	signed := explicit.take(0x30)
	if len(info) != 0 || len(explicit) != 0 || len(signed.take(0x02)) == 0 || signed.take(0x31) == nil {
		return nil
	}
	encap := signed.take(0x30)
	if string(encap.take(0x06)) != idData {
		return nil
	}
	content := encap.take(0xa0)
	if len(encap) != 0 {
		return nil
	}
	if text := content.take(0x04); text != nil && len(content) == 0 {
		return text
	}
	chunks := content.take(0x24)
	if len(content) != 0 {
		return nil
	}
	var text []byte
	for len(chunks) > 0 {
		chunk := chunks.take(0x04)
		if chunk == nil {
			return nil
		}
		text = append(text, chunk...)
	}
	return text
}

// cmsFields is a cursor over siblings in a BER container.
type cmsFields []byte

func (fields *cmsFields) take(tag byte) cmsFields {
	data := *fields
	if len(data) < 2 || data[0] != tag {
		return nil
	}
	if data[1] != 0x80 {
		var value asn1.RawValue
		rest, err := asn1.Unmarshal(data, &value)
		if err != nil {
			return nil
		}
		*fields = rest
		return value.Bytes
	}

	// Streaming CMS uses indefinite lengths. Count nested containers
	// iteratively, skipping definite values (including certificates) whole.
	if tag&0x20 == 0 {
		return nil
	}
	rest := data[2:]
	depth := 1
	for len(rest) >= 2 {
		switch {
		case rest[0] == 0 && rest[1] == 0:
			depth--
			if depth == 0 {
				*fields = rest[2:]
				return data[2 : len(data)-len(rest)]
			}
			rest = rest[2:]
		case rest[0]&0x20 != 0 && rest[1] == 0x80:
			depth++
			rest = rest[2:]
		default:
			var value asn1.RawValue
			next, err := asn1.Unmarshal(rest, &value)
			if err != nil {
				return nil
			}
			rest = next
		}
	}
	return nil
}
