package mime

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
	text, ok := content.octets(nil, 0)
	if !ok || len(content) != 0 {
		return nil
	}
	return text
}

// Constructed OCTET STRINGs can themselves contain constructed segments.
// Bound recursion and append all leaves into the same buffer.
func (fields *cmsFields) octets(dst []byte, depth int) ([]byte, bool) {
	if chunk := fields.take(0x04); chunk != nil {
		if depth == 0 {
			return chunk, true
		}
		return append(dst, chunk...), true
	}
	if depth >= 32 {
		return nil, false
	}
	chunks := fields.take(0x24)
	if chunks == nil {
		return nil, false
	}
	for len(chunks) > 0 {
		var ok bool
		dst, ok = chunks.octets(dst, depth+1)
		if !ok {
			return nil, false
		}
	}
	return dst, true
}

// cmsFields is a cursor over siblings in a BER container.
type cmsFields []byte

func (fields *cmsFields) take(tag byte) cmsFields {
	data := *fields
	if len(data) < 2 || data[0] != tag {
		return nil
	}
	if data[1] != 0x80 {
		return fields.takeDefinite()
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
			if rest.takeDefinite() == nil {
				return nil
			}
		}
	}
	return nil
}

// takeDefinite consumes a single-byte tag and a definite BER length.
// Unlike DER, BER permits leading zeroes and long form for short values.
func (fields *cmsFields) takeDefinite() cmsFields {
	data := *fields
	if data[0]&0x1f == 0x1f {
		return nil // high-tag-number form
	}
	n := int(data[1])
	data = data[2:]
	if n >= 128 {
		width := n & 0x7f
		if width == 0 || width == 127 || width > len(data) {
			return nil
		}
		n = 0
		for _, b := range data[:width] {
			if n > len(data)>>8 {
				return nil
			}
			n = n<<8 | int(b)
		}
		data = data[width:]
	}
	if n > len(data) {
		return nil
	}
	*fields = data[n:]
	return data[:n]
}
