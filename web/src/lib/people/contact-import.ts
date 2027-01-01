import { listCardDAVBooks } from '../api/generated/api/api';
import type { ImportPeopleFileFormat, PersonImportCounts, PersonImportLeftOut } from '../api/generated/models';
import type { APIClient } from '../api/client';
import { normalizeMime } from '../explore/labels';

export type ImportSource = 'apple' | 'google' | 'linkedin' | 'facebook';

export interface ImportSourceOption {
  id: ImportSource;
  label: string;
  format: ImportPeopleFileFormat;
  accept: string;
  hint: string;
  howTo: readonly string[];
}

export const IMPORT_SOURCES: readonly [ImportSourceOption, ...ImportSourceOption[]] = [
  {
    id: 'apple', label: 'Apple', format: 'vcard', accept: '.vcf,.vcard', hint: 'vCard (.vcf or .vcard) files only',
    howTo: ['Open Apple Contacts.', 'Choose File → Export → Export vCard.'],
  },
  {
    id: 'google', label: 'Google', format: 'google_csv', accept: '.csv', hint: 'Google CSV (.csv) files only',
    howTo: ['Open Google Contacts.', 'Choose Export, then Google CSV.'],
  },
  {
    id: 'linkedin', label: 'LinkedIn', format: 'linkedin_csv', accept: '.csv', hint: 'Connections.csv only',
    howTo: ['On LinkedIn, choose Get a copy of your data.', 'Select Connections.', 'Unzip the download to find Connections.csv.'],
  },
  {
    id: 'facebook', label: 'Facebook', format: 'facebook_json', accept: '.json', hint: 'friends.json only',
    howTo: ['On Facebook, choose Download your information.', 'Select JSON and Friends and followers.', 'Unzip the download to find friends.json.'],
  },
];

/** The daemon stops reading at this size, so a larger file never gets a clear answer. */
export const MAX_IMPORT_BYTES = 10 * 1024 * 1024;

/** Whether a file looks like a contact card. The daemon decides by its content. */
export function isContactCard(filename: string, mimeType: string): boolean {
  const name = filename.trim().toLowerCase();
  const mime = normalizeMime(mimeType);
  // iMessage shares places as vCards of this type.
  if (mime === 'text/x-vlocation') return false;
  // Telegram Desktop exports shared contacts as .vcard, which not every host types as one.
  return name.endsWith('.vcf') || name.endsWith('.vcard') || ['text/vcard', 'text/x-vcard'].includes(mime);
}

/** Books that publish everyone saved; null when they couldn't be read. */
export async function publishingBooks(options: APIClient & { signal?: AbortSignal }): Promise<string[] | null> {
  const read = await listCardDAVBooks(undefined, options).catch(() => undefined);
  return read?.data?.books?.filter((book) => book.publish_policy === 'all').map((book) => book.name) ?? null;
}

export interface ReportLine {
  key: 'created' | 'with_history' | 'matched' | 'review' | 'failed' | 'skipped' | 'left_out';
  text: string;
}

export function reportLines(counts: PersonImportCounts, leftOut: readonly PersonImportLeftOut[] = []): ReportLine[] {
  // The daemon moves a new person with conversations from created to with_history.
  const added = counts.created + counts.with_history;
  const details = leftOut.reduce((total, item) => total + item.count, 0);
  const lines: [ReportLine['key'], number, string][] = [
    ['created', added, added === 1 ? 'new person' : 'new people'],
    ['with_history', counts.with_history, 'of them with past conversations'],
    ['matched', counts.matched, counts.matched === 1 ? 'matched a saved person' : 'matched saved people'],
    ['review', counts.review, 'to review'],
    ['failed', counts.failed, 'could not be imported'],
    ['skipped', counts.skipped, 'skipped'],
    ['left_out', details, details === 1 ? 'detail left out' : 'details left out'],
  ];
  return lines.filter(([, count]) => count > 0).map(([key, count, words]) => ({ key, text: `${count.toLocaleString()} ${words}` }));
}

const ENTRY_REASONS: Record<string, string> = {
  no_name: 'no name',
  group_card: 'a group, not a person',
  unreadable: "couldn't be read",
  'invalid name': "name can't be used",
};

const LEFT_OUT_REASONS: Record<string, string> = {
  unsupported: 'not supported yet',
  value: 'not usable',
  metadata: 'label or preferred mark not saved',
  kept: 'you already have a different value',
  ambiguous: 'matches more than one person or organization',
};

export function entryReason(error: string): string {
  return ENTRY_REASONS[error] ?? error;
}

export function leftOutText({ kind, count, reason }: PersonImportLeftOut): string {
  return `${count.toLocaleString()} ${kind}: ${LEFT_OUT_REASONS[reason] ?? reason}`;
}
