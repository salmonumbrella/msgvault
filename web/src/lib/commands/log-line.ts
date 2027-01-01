import { foldText } from '@kenn-io/kit-ui';
import type { APIClient } from '../api/client';
import { palettePeoplePage, type PalettePerson } from './people-palette';

export interface LogPage {
  text: string;
  people: PalettePerson[];
  more: boolean;
}

export async function searchLogPeople(
  client: APIClient, line: string, signal: AbortSignal, previous: LogPage[] = [],
): Promise<LogPage[]> {
  const words = line.trim().split(/\s+/).filter(Boolean);
  const search = async (count: number) => {
    const text = words.slice(0, count).join(' ');
    const page = previous[count - 1];
    if (page?.text === text) return page;
    return { text, ...await palettePeoplePage(client, text, { limit: 100 }, signal) };
  };
  const pages = await Promise.all(words.slice(0, 4).map((_, i) => search(i + 1)));
  while (pages.length < words.length && pages.at(-1)?.more) pages.push(await search(pages.length + 1));
  return pages;
}

/** Pass the text after >. A choice replaces the name and keeps body verbatim. */
export function logLine(line: string, pages: LogPage[] = [], chosen?: PalettePerson): {
  person?: PalettePerson;
  people: PalettePerson[];
  body: string;
  search?: string;
} {
  const text = line.trimStart();
  if (chosen && (text === chosen.label || text.startsWith(chosen.label + ' '))) {
    return { person: chosen, people: [], body: text.slice(chosen.label.length).trimStart() };
  }

  const words = [...text.matchAll(/\S+/g)];
  const typed = words.map(word => word[0]).join(' ');
  const people = new Map<number, PalettePerson>();
  for (let i = 0; i < words.length; i++) {
    if (i >= 4 && !pages[i - 1].more) break;
    const page = pages[i];
    if (page?.text !== words.slice(0, i + 1).join(' ')) return { search: typed, people: [], body: '' };
    for (const person of page.people) people.set(person.id, person);
  }

  const query = foldText(typed);
  const growing: PalettePerson[] = [];
  let longest = '';
  let same: PalettePerson[] = [];
  for (const person of people.values()) {
    const name = foldText(person.label.replace(/\s+/g, ' '));
    if (name.startsWith(query)) growing.push(person);
    if (query !== name && !query.startsWith(name + ' ')) continue;
    if (name.length > longest.length) {
      longest = name;
      same = [];
    }
    if (name === longest) same.push(person);
  }
  if (!longest || growing.length > 1 || (growing.length && longest !== query)) return { people: growing, body: '' };
  const count = longest.split(' ').length;
  const body = text.slice(words[count]?.index ?? text.length);
  // A namesake may be on the next page of the search for this name.
  if (same.length > 1 || (pages[count - 1] ?? pages.at(-1))?.more) return { people: same, body };
  return { person: same[0], people: [], body };
}
