import { jsonCodec, Setting, type PaletteCommand } from '@kenn-io/kit-ui';
import type { APIClient } from '../api/client';
import { listDirectoryPeople, listPersonIdentities } from '../api/generated/api/api';
import { errorMessage } from '../api/session.svelte';
import { dialTarget } from '../people/contact-links';
import { compactDate } from '../util/dates';

export interface PalettePerson {
  id: number;
  label: string;
  name?: string;
  description?: string;
}

async function contactLabel(id: number, client: APIClient, signal: AbortSignal) {
  try {
    // A sender's addresses are on the linked identities, not in the profile's contact points.
    const { data } = await listPersonIdentities({ id }, { ...client, signal });
    const identities = data?.identities ?? [];
    return (identities.find(item => item.kind === 'email') ?? identities.find(item => item.kind === 'phone'))?.value;
  } catch {
    signal.throwIfAborted();
    return undefined;
  }
}

// `q` does not read linked senders' addresses; `address` matches them literally.
function directorySearch(text: string) {
  const typed = text.trim();
  if (typed.includes('@')) return { address: typed };
  // Stored phone numbers have no spaces or punctuation.
  const phone = dialTarget(typed) ?? '';
  return phone.length >= 7 ? { address: phone } : { q: typed };
}

export async function findPalettePeople(client: APIClient, text: string, signal: AbortSignal): Promise<PalettePerson[]> {
  const { data, error } = await listDirectoryPeople({ ...directorySearch(text), limit: 20 }, { ...client, signal });
  if (!data) throw new Error(errorMessage(error, "Couldn't search people"));

  return Promise.all(data.people.map(async person => {
    const { id, last_contact_at } = person;
    const name = person.display_name?.trim() || undefined;
    const label = name || await contactLabel(id, client, signal) || `Person ${id}`;
    const description = [
      person.organizations.join(', '),
      last_contact_at && `Last contact ${compactDate(last_contact_at)}`,
    ].filter(Boolean).join(' · ') || undefined;
    return { id, label, name, description };
  }));
}

export function personRow(
  { id, label, description }: Pick<PalettePerson, 'id' | 'label' | 'description'>,
  section: 'People' | 'Recent',
): PaletteCommand {
  return { id: `person:${id}`, label, section, description, avatar: { name: label } };
}

export function canCreatePerson(text: string, people: PalettePerson[]): boolean {
  const fold = (value: string) => value.normalize('NFC').trim().replace(/\s+/g, ' ').toLowerCase();
  const name = fold(text);
  return /\p{L}/u.test(name) && !/[@:]/.test(name)
    && !people.some(person => person.name && fold(person.name) === name);
}

type RecentPerson = Pick<PalettePerson, 'id' | 'label'>;
const recentLimit = 10;
const arrayCodec = jsonCodec(Array.isArray);

export class RecentPeople {
  private saved = new Setting<RecentPerson[]>('msgvault.palette.recent-people', [], {
    parse(text) {
      const people: RecentPerson[] = [];
      for (const entry of arrayCodec.parse(text) ?? []) {
        if (!Number.isSafeInteger(entry?.id) || entry.id <= 0 || typeof entry.label !== 'string' || !entry.label.trim()) continue;
        if (!people.some(person => person.id === entry.id)) people.push({ id: entry.id, label: entry.label });
        if (people.length === recentLimit) break;
      }
      return people;
    },
    format: arrayCodec.format,
  });

  get people(): RecentPerson[] {
    return this.saved.value;
  }

  remember({ id, label }: RecentPerson): void {
    this.saved.set([{ id, label }, ...this.people.filter(person => person.id !== id)].slice(0, recentLimit));
  }

  relabel(id: number, label: string): void {
    if (!this.people.some(person => person.id === id && person.label !== label)) return;
    this.saved.set(this.people.map(person => person.id === id ? { id, label } : person));
  }

  forget(id: number): void {
    const remaining = this.people.filter(person => person.id !== id);
    if (remaining.length !== this.people.length) this.saved.set(remaining);
  }
}
