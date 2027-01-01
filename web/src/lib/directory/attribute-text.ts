// Unicode White_Space matches Go's unicode.IsSpace set used by
// strings.TrimSpace. In particular it trims U+0085 but preserves U+FEFF.
export function trimAttributeText(value: string): string {
  return value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
}

// The server matches tags by trimmed lowercase, so accents still tell two tags
// apart. Go's strings.ToLower maps one code point to one, which JavaScript's
// whole-string toLowerCase does not (İ, and a final Σ).
export function tagKey(value: string): string {
  return Array.from(trimAttributeText(value), ch => String.fromCodePoint(ch.toLowerCase().codePointAt(0)!)).join('');
}

// Array iteration counts Unicode code points, matching Go's []rune length.
export function attributeTextLength(value: string): number {
  return [...value].length;
}
