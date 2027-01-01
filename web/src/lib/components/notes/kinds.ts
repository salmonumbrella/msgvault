import type { DailyNoteEntryKind } from '../../api/generated/models';

export type NoteKind = DailyNoteEntryKind;

export const NOTE_KINDS: { value: NoteKind; label: string }[] = [
  { value: 'note', label: 'Note' },
  { value: 'call', label: 'Call' },
  { value: 'meeting', label: 'Meeting' },
  { value: 'email', label: 'Email' },
];
