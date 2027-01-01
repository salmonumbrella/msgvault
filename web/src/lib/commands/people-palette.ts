import { jsonCodec, Setting, type PaletteCommand } from '@kenn-io/kit-ui';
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

  const people = await Promise.all(data.people.map(async person => {
    const { id, last_contact_at } = person;
    const label = person.display_name?.trim() || await contactLabel(id, client, signal).catch(() => undefined) || `Person ${id}`;
    const description = [
      person.organizations.join(', '),
      last_contact_at && `Last contact ${compactDate(last_contact_at)}`,
    ].filter(Boolean).join(' · ') || undefined;
    return { id, label, description, summary: person };
  }));
  return { people, more: !!data.next_cursor };
}

export function personRow({ id, label, description }: PalettePerson, section: 'People' | 'Recent'): PaletteCommand {
  return { id: `person:${id}`, label, section, description, avatar: { name: label } };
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
