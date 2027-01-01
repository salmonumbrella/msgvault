import { foldText } from '@kenn-io/kit-ui';
import type { APIClient } from '../api/client';
import { nameKey, palettePeoplePage, WORD, type PalettePerson } from './people-palette';

// What may follow a name: a comma or the like, or full stops and then a space or the end.
const NAME_END = /^(?:[,;:.!?]*[,;:!?]|\.*(?=\s|$))/;

/** Whether the folded line starts with this whole folded name. */
const written = (query: string, name: string) => query.startsWith(name) && NAME_END.test(query.slice(name.length));

export interface LogPage {
  text: string;
  people: PalettePerson[];
  more: boolean;
}

export async function searchLogPeople(
  client: APIClient, line: string, signal: AbortSignal, previous: LogPage[] = [],
): Promise<LogPage[]> {
  const words = line.match(WORD) ?? [];
  const pages: LogPage[] = [];
  // Every word of a query must match, so after a last page a longer one finds nobody new.
  for (let i = 0; i < words.length && (!i || pages[i - 1]!.more); i++) {
    const text = words.slice(0, i + 1).join(' ');
    // The server refuses a long query, and note words can make one: clip only what is sent.
    pages.push(previous[i]?.text === text
      ? previous[i]!
      : { text, ...await palettePeoplePage(client, text.slice(0, 200), { limit: 100 }, signal) });
  }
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
  if (chosen && text.startsWith(chosen.label)) {
    const after = text.slice(chosen.label.length);
    const end = NAME_END.exec(after);
    // A longer name written in full takes the line back from the choice.
    const longer = pages.some(page => page.people.some(({ label }) =>
      nameKey(label).length > nameKey(chosen.label).length && written(nameKey(text), nameKey(label))));
    if (end && !longer) return { person: chosen, people: [], body: after.slice(end[0].length).trimStart() };
  }

  const words = [...text.matchAll(WORD)];
  const typed = words.map(word => word[0]).join(' ');
  const people = new Map<number, PalettePerson>();
  for (let i = 0; i < words.length; i++) {
    if (i && !pages[i - 1]!.more) break;
    const page = pages[i];
    if (page?.text !== words.slice(0, i + 1).join(' ')) return { search: typed, people: [], body: '' };
    for (const person of page.people) people.set(person.id, person);
  }

  const query = foldText(typed);
  const growing: PalettePerson[] = [];
  let longest = '';
  let same: PalettePerson[] = [];
  for (const person of people.values()) {
    const name = nameKey(person.label);
    if (name.startsWith(query)) growing.push(person);
    if (!written(query, name)) continue;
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
  if (same.length > 1 || pages[count - 1]?.more) return { people: same, body };
  return { person: same[0], people: [], body };
}
