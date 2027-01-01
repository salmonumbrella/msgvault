import { foldText, jsonCodec, Setting, type PaletteCommand } from '@kenn-io/kit-ui';
import CalendarClock from '@lucide/svelte/icons/calendar-clock';
import NotebookPen from '@lucide/svelte/icons/notebook-pen';
import User from '@lucide/svelte/icons/user';
import UsersRound from '@lucide/svelte/icons/users-round';
import type { APIClient } from '../api/client';
import { listDirectoryPeople, listPersonIdentities } from '../api/generated/api/api';
import type { DirectoryPersonSummary, ListDirectoryPeopleParams } from '../api/generated/models';
import { errorMessage } from '../api/session.svelte';
import { dialTarget } from '../people/contact-links';
import { compactDate } from '../util/dates';

export interface PalettePerson {
  id: number;
  label: string;
  description?: string;
  summary?: DirectoryPersonSummary;
}

/** A line's words. Punctuation such as a comma ends one, so it ends a name too. */
export const WORD = /[^\s,;:!?]+[,;:!?]*|[,;:!?]+/g;

/** What two names are compared by. */
export const nameKey = (name: string) => foldText((name.match(WORD) ?? []).join(' '));

/** The people whose name no other of `people` has. */
export function uniquelyNamed<T extends PalettePerson>(people: T[]): T[] {
  const keys = people.map(person => nameKey(person.label));
  return people.filter((_, i) => keys.indexOf(keys[i]!) === keys.lastIndexOf(keys[i]!));
}

async function contactLabel(id: number, client: APIClient, signal: AbortSignal) {
  // A sender's addresses are on the linked identities, not in the profile's contact points.
  const { data } = await listPersonIdentities({ id }, { ...client, signal });
  const identities = data?.identities ?? [];
  return (identities.find(item => item.kind === 'email') ?? identities.find(item => item.kind === 'phone'))?.value;
}

// `q` does not read linked senders' addresses; `address` matches them literally.
function directorySearch(text: string) {
  const typed = text.trim();
  if (!typed) return {};
  if (typed.includes('@')) return { address: typed };
  // Stored phone numbers have no spaces or punctuation.
  const phone = dialTarget(typed) ?? '';
  return phone.length >= 7 ? { address: phone } : { q: typed };
}

/** Whether the text is searched as an email address or a phone number, which the People list can't do. */
export function searchesAddress(text: string): boolean {
  return 'address' in directorySearch(text);
}

export async function findPalettePeople(
  client: APIClient,
  text: string,
  filters: ListDirectoryPeopleParams,
  signal: AbortSignal,
): Promise<PalettePerson[]> {
  return (await palettePeoplePage(client, text, { ...filters, limit: 20 }, signal)).people;
}

export async function palettePeoplePage(
  client: APIClient, text: string, params: ListDirectoryPeopleParams, signal: AbortSignal,
) {
  const { data, error } = await listDirectoryPeople({ ...params, ...directorySearch(text) }, { ...client, signal });
  if (!data) throw new Error(errorMessage(error, "Couldn't search people"));

  const contact = (id: number) => contactLabel(id, client, signal).catch(() => undefined);
  const people = await Promise.all(data.people.map(async person => {
    const { id, last_contact_at } = person;
    const label = person.display_name?.trim() || await contact(id) || `Person ${id}`;
    const description = [
      person.organizations.join(', '),
      last_contact_at && `Last contact ${compactDate(last_contact_at)}`,
    ].filter(Boolean).join(' · ') || undefined;
    return { id, label, description, summary: person };
  }));
  // Namesakes can have the same details, or none, so each also gets an address to be told apart by.
  const unique = new Set(uniquelyNamed(people));
  const told = await Promise.all(people.map(async person => {
    if (unique.has(person)) return person;
    const address = await contact(person.id) ?? `Person ${person.id}`;
    return { ...person, description: [address, person.description].filter(Boolean).join(' · ') };
  }));
  return { people: told, more: !!data.next_cursor };
}

/** A palette row, or one of its actions, that carries the person it is about. */
export type PersonCommand = PaletteCommand & { person: PalettePerson };

const PERSON_ACTIONS = [
  { action: 'open', label: 'Open', combo: 'o', icon: User },
  { action: 'note', label: 'Log a note', combo: 'n', icon: NotebookPen },
  { action: 'group', label: 'Add to group', combo: 'l', icon: UsersRound },
  { action: 'list', label: 'Keep in touch', combo: 't', icon: CalendarClock },
] as const;

export type PersonAction = (typeof PERSON_ACTIONS)[number]['action'];

export function personRow(person: PalettePerson, section: 'People' | 'Recent'): PersonCommand {
  const { id, label, description } = person;
  const actions = PERSON_ACTIONS.map(({ action, ...row }) =>
    ({ ...row, id: `person:${id}:${action}`, person, keepOpen: action !== 'open' }));
  return { id: `person:${id}`, label, section, description, avatar: { name: label }, person, actions };
}

/** A row that only says something. */
export function notice(label: string, section?: string, description?: string): PaletteCommand {
  return { id: 'palette:notice', label, description, section, disabled: true };
}

export function canCreatePerson(text: string, people: PalettePerson[]): boolean {
  const fold = (value: string) => value.normalize('NFC').trim().replace(/\s+/g, ' ').toLowerCase();
  const name = fold(text);
  return /\p{L}/u.test(name) && !/[@:]/.test(name)
    && !people.some(person => fold(person.label) === name);
}

type RecentPerson = Pick<PalettePerson, 'id' | 'label'>;

export class RecentPeople {
  private saved = new Setting<RecentPerson[]>('msgvault.palette.recent-people', [], jsonCodec(Array.isArray));

  get people(): RecentPerson[] {
    return this.saved.value;
  }

  remember({ id, label }: RecentPerson): void {
    this.saved.set([{ id, label }, ...this.people.filter(person => person.id !== id)].slice(0, 10));
  }

  relabel(id: number, label: string): void {
    this.saved.set(this.people.map(person => person.id === id ? { id, label } : person));
  }

  forget(id: number): void {
    this.saved.set(this.people.filter(person => person.id !== id));
  }
}
