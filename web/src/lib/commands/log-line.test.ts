import { expect, it } from 'vitest';
import { createAPIClient } from '../api/client';
import { directoryPerson } from '../directory/entity-data.test-support';
import { logLine, searchLogPeople } from './log-line';

function directory(names: string[], fullThrough = 0) {
  const queries: string[] = [];
  const client = createAPIClient(async input => {
    const { pathname, searchParams: params } = new URL((input as Request).url);
    // Namesakes are told apart by their addresses.
    if (pathname.endsWith('/identities')) return Response.json({ identities: [] });
    expect(params.get('limit')).toBe('100');
    const q = params.get('q')!;
    queries.push(q);
    const people = names.map((display_name, i) => directoryPerson(i + 1, { display_name }));
    return Response.json({ people, next_cursor: q.split(' ').length <= fullThrough ? 'more' : undefined });
  });
  return { queries, search: (line: string) => searchLogPeople(client, line, new AbortController().signal) };
}

it('waits for a growing name and uses the longest whole name', async () => {
  const { search } = directory(['Ada', 'Ada Rivers']);
  expect(logLine('Ada R', await search('Ada R')).people.map(p => p.label)).toEqual(['Ada Rivers']);
  expect(logLine('Adam', await search('Adam')).person).toBeUndefined();
  const line = ' ada  RIVERS sent  the deck';
  const pages = await search(line);
  expect(logLine(line, pages)).toMatchObject({ person: { id: 2, summary: { display_name: 'Ada Rivers' } }, body: 'sent  the deck' });
  expect(logLine(line + ' today', pages)).toMatchObject({ person: { id: 2 }, body: 'sent  the deck today' });
  const chosen = logLine(line, pages).person!;
  // A choice of the shorter name does not outlast typing the longer one.
  const shorter = pages[0]!.people[0];
  const longer = 'Ada Rivers sent the deck';
  expect(logLine(longer, await search(longer), shorter)).toMatchObject({ person: { id: 2 }, body: 'sent the deck' });
  for (const typed of ['Ada Rivers, sent the deck', 'Ada Rivers,sent the deck', 'Ada Rivers. sent the deck']) {
    expect(logLine(typed, await search(typed))).toMatchObject({ person: { id: 2 }, body: 'sent the deck' });
    expect(logLine(typed, [], chosen)).toMatchObject({ person: chosen, body: 'sent the deck' });
  }
});

it('folds accents but requires a choice for namesakes, keeping the note through edits', async () => {
  const line = 'Jose tag:x  sent';
  const lone = await directory(['José']).search(line);
  expect(logLine(line, lone).person?.label).toBe('José');
  const pages = await directory(['Jose', 'José']).search(line);
  const result = logLine(line, pages);
  expect(result.person).toBeUndefined();
  expect(result.people.map(p => p.id)).toEqual([1, 2]);
  const chosen = result.people[1];
  const edited = chosen.label + ' ' + result.body + ' today';
  expect(logLine(edited, [], chosen)).toMatchObject({ person: chosen, body: 'tag:x  sent today' });
  expect(logLine('Joséa sent', [], chosen)).toEqual({ search: 'Joséa sent', people: [], body: '' });
});

it('requires a choice when the name search has another page, even if the note search does not', async () => {
  const line = 'Ada called';
  const pages = await directory(['Ada'], 1).search(line);
  expect(logLine(line, pages)).toEqual({ people: pages[0].people, body: 'called' });
  // The server refuses a long query; the page still answers for every word.
  const long = 'Ada ' + 'x'.repeat(300);
  const { queries, search } = directory(['Ada'], 1);
  expect((await search(long))[1]!.text).toBe(long);
  expect(queries).toEqual(['Ada', long.slice(0, 200)]);
});

it.each([0, 4])('finds a five-word name with full pages through word %i', async full => {
  const name = 'Ada Bea Cee Dee Rivers';
  const line = name + ' called';
  const { queries, search } = directory([name], full);
  const pages = await search(line);
  expect(queries).toEqual(full ? ['Ada', 'Ada Bea', 'Ada Bea Cee', 'Ada Bea Cee Dee', name] : ['Ada']);
  expect(logLine(line, pages)).toMatchObject({ person: { label: name }, body: 'called' });
});
