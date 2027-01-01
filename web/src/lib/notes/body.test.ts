import { describe, expect, it } from 'vitest';

import { mentionToken, noteSegments } from './body';
import corpus from './link-corpus.json';

describe('noteSegments', () => {
  it.each(corpus)('finds the same links as the daemon in $text', ({ text, urls }) => {
    const links = noteSegments(text).flatMap((part) => (part.kind === 'link' ? [part.url] : []));
    expect([...new Set(links)]).toEqual(urls);
  });

  it('splits mentions and links', () => {
    expect(noteSegments('Met @[Rowan Vale](person:12) at https://example.com/a.')).toEqual([
      { kind: 'text', text: 'Met ' },
      { kind: 'mention', label: 'Rowan Vale', personID: 12 },
      { kind: 'text', text: ' at ' },
      { kind: 'link', url: 'https://example.com/a' },
      { kind: 'text', text: '.' },
    ]);
  });

  it('leaves javascript: and malformed tokens as text', () => {
    const text = '@[x](person:abc) javascript:alert(1) @[x](person:0)';
    expect(noteSegments(text)).toEqual([{ kind: 'text', text }]);
  });

  it('keeps links inside a sanitized mention label', () => {
    const token = mentionToken('A]\nhttps://example.com', 7);
    expect(noteSegments('@' + token)).toEqual([
      { kind: 'mention', label: 'A  https://example.com', personID: 7 },
    ]);
  });
});
