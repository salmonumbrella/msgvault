import { linkify } from '../components/reader/chat-thread';

export type NoteSegment =
  | { kind: 'text'; text: string }
  | { kind: 'mention'; label: string; personID: number }
  | { kind: 'link'; url: string };

// MentionTextarea keeps the trigger character before the inserted text.
export function mentionToken(label: string, personID: number): string {
  return `[${label.replace(/[\]\r\n]/g, ' ')}](person:${personID})`;
}

export function noteSegments(body: string): NoteSegment[] {
  const segments: NoteSegment[] = [];
  function appendText(text: string) {
    for (const part of linkify(text)) {
      segments.push(part.href ? { kind: 'link', url: part.href } : { kind: 'text', text: part.text });
    }
  }

  let start = 0;
  for (const match of body.matchAll(/@\[([^\]\r\n]+)\]\(person:([0-9]+)\)/g)) {
    const personID = Number(match[2]);
    if (!Number.isSafeInteger(personID) || personID <= 0) continue;
    appendText(body.slice(start, match.index));
    segments.push({ kind: 'mention', label: match[1], personID });
    start = match.index + match[0].length;
  }
  appendText(body.slice(start));
  return segments;
}
