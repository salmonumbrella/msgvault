import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { dismissFlash, FlashBanner, getFlashes, type PaletteCommand } from '@kenn-io/kit-ui';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { createAPIClient } from '../../api/client';
import { RecentPeople } from '../../commands/people-palette';
import { directoryPerson, pathOf, requestOf } from '../../directory/entity-fixtures.test-support';
import PeoplePalette from './PeoplePalette.svelte';

const RECENT_KEY = 'msgvault.palette.recent-people';
const person = (id: number, name: string) => directoryPerson(id, { display_name: name, organizations: ['Example Labs'] });

function renderPalette(
  answer: (query: string) => Response | Promise<Response>,
  create = () => Response.json({ id: 9 }, { status: 201 }),
  commands: PaletteCommand[] = [{ id: 'go:relationships', label: 'People', section: 'Go to' }],
  lists: Record<string, (params: URLSearchParams) => Response | Promise<Response>> = {},
) {
  const searches: string[] = [];
  const filtered: Record<string, string>[] = [];
  const writes: unknown[] = [];
  const client = createAPIClient(async (input) => {
    const request = requestOf(input);
    const path = pathOf(request);
    if (path === '/api/v1/people/directory') {
      const params = new URL(request.url).searchParams;
      const query = params.get('q')!;
      searches.push(query);
      filtered.push(Object.fromEntries(params));
      return answer(query);
    }
    if (path === '/api/v1/people/create') {
      writes.push(await request.json());
      return create();
    }
    const list = lists[path];
    if (list) return list(new URL(request.url).searchParams);
    throw new Error(`unexpected ${request.method} ${path}`);
  });
  const opened = vi.fn();
  const created = vi.fn();
  const ran: string[] = [];
  const shown = vi.fn();
  const { rerender } = render(PeoplePalette, {
    open: true,
    client,
    recentPeople: new RecentPeople(),
    onopenperson: opened,
    onshowpeople: shown,
    oncreated: created,
    commands,
    fallbacks: (query: string) => [{ id: 'search:archive', label: `Search archive for "${query}"`, section: 'Search' }],
    onrun: (command: PaletteCommand) => ran.push(command.id),
  });
  return { searches, filtered, writes, opened, created, ran, shown, rerender };
}

const people = (...rows: ReturnType<typeof person>[]) => Response.json({ people: rows });
const type = (value: string) => fireEvent.input(screen.getByRole('combobox'), { target: { value } });
const enter = () => fireEvent.keyDown(screen.getByRole('combobox'), { key: 'Enter' });
const options = () => screen.queryAllByRole('option').map((option) => option.textContent!.replace(/\s+/g, ' ').trim());

const headings = () => [...document.querySelectorAll('.kit-command-palette__section')].map((heading) => heading.textContent!.trim());
const pills = () => screen.queryAllByRole('button', { name: /^Remove / }).map((button) => button.getAttribute('aria-label')!.slice(7));
const box = () => (screen.getByRole('combobox') as HTMLInputElement).value;
const key = (name: string) => fireEvent.keyDown(screen.getByRole('combobox'), { key: name });
const filterRows = ['Company', 'Tag', 'Group', 'Keep in touch', 'Last contact'];
const showAll = () => screen.queryByRole('option', { name: 'Show all in People' });
const tags = () => Response.json({ categories: [{ value: 'investor', person_count: 2 }, { value: 'mentor', person_count: 1 }] });
const lists = {
  '/api/v1/people/categories': tags,
  '/api/v1/person-groups': () => Response.json({ groups: [{ id: 4, name: 'Board' }] }),
};

beforeEach(() => localStorage.clear());
afterEach(() => {
  cleanup();
  for (const flash of [...getFlashes()]) dismissFlash(flash.id);
});

it('lists people in the server order, and Enter opens and remembers the first', async () => {
  const { opened, searches } = renderPalette(() => people(person(7, 'Ada Rivers'), person(8, 'Adam Lane')));
  await type('ada');
  await screen.findByRole('option', { name: /Ada Rivers/ });
  expect(searches).toEqual(['ada']);
  expect(options()).toEqual([
    expect.stringMatching(/Ada Rivers.*Example Labs/),
    expect.stringContaining('Adam Lane'),
    'Show all in People',
    'Search archive for "ada"',
    'Create person "ada"',
  ]);
  expect(headings()).toEqual(['People', 'Search', 'Create']);
  await enter();
  expect(opened).toHaveBeenCalledExactlyOnceWith(7);
  expect(JSON.parse(localStorage.getItem(RECENT_KEY)!)).toEqual([{ id: 7, label: 'Ada Rivers' }]);
});

it('runs a command typed exactly ahead of a matching person', async () => {
  const { ran, opened } = renderPalette(() => people(person(4, 'People Ops Example')), undefined, [
    { id: 'go:relationships', label: 'People', section: 'Go to' },
    { id: 'open-grouping', label: 'Group by…', section: 'Actions', children: [{ id: 'group:people', label: 'People' }] },
  ]);
  await type('people');
  await screen.findByRole('option', { name: /People Ops Example/ });
  expect(options().slice(0, 2)).toEqual(['People', 'Group by… › People']);
  const headings = [...document.querySelectorAll('.kit-command-palette__section')];
  expect(headings.slice(0, 2).map((heading) => heading.textContent!.trim())).toEqual(['Go to', 'Actions']);
  await enter();
  expect(ran).toEqual(['go:relationships']);
  expect(opened).not.toHaveBeenCalled();

  // A disabled parent hosts no child, so Enter opens the person.
  cleanup();
  const disabled = renderPalette(() => people(person(4, 'Source Example')), undefined, [
    { id: 'open-grouping', label: 'Group by…', disabled: true, children: [{ id: 'group:source', label: 'Source' }] },
  ]);
  await type('source');
  await screen.findByRole('option', { name: /Source Example/ });
  await enter();
  expect(disabled.opened).toHaveBeenCalledExactlyOnceWith(4);
  expect(disabled.ran).toEqual([]);
});

it('keeps rows for earlier text listed but disabled, and drops them with the text', async () => {
  const { ran, opened } = renderPalette((query) =>
    query === 'ada' ? people(person(7, 'Ada Rivers')) : new Promise<Response>(() => {}),
  );
  await type('ada');
  await screen.findByRole('option', { name: /Ada Rivers/ });
  await type('');
  await type('bo');
  expect(screen.queryByRole('option', { name: /Ada Rivers/ })).toBeNull();
  await type('ada');
  await screen.findByRole('option', { name: /Ada Rivers/ });
  await type('adam');
  expect(screen.getByRole('option', { name: /Ada Rivers/ }).getAttribute('aria-disabled')).toBe('true');
  expect(screen.queryByRole('option', { name: /Create person/ })).toBeNull();
  await enter();
  expect(ran).toEqual(['search:archive']);
  expect(opened).not.toHaveBeenCalled();
});

it('never replaces a newer answer with a late one', async () => {
  let finishEarlier!: (response: Response) => void;
  const earlier = new Promise<Response>((resolve) => (finishEarlier = resolve));
  const { searches } = renderPalette((query) => (query === 'ad' ? earlier : people(person(7, 'Ada Rivers'))));
  await type('ad');
  await waitFor(() => expect(searches).toEqual(['ad']));
  await type('ada');
  await screen.findByRole('option', { name: /Ada Rivers/ });
  finishEarlier(people(person(8, 'Adam Lane')));
  await new Promise((resolve) => setTimeout(resolve, 20));
  expect(screen.queryByRole('option', { name: /Adam Lane/ })).toBeNull();
  expect(screen.getByRole('option', { name: /Ada Rivers/ })).toBeTruthy();
});

it('shows three recent people when empty and none among other matches', async () => {
  localStorage.setItem(RECENT_KEY, JSON.stringify([1, 2, 3, 4].map((id) => ({ id, label: `Recent ${id}` }))));
  const { opened, searches } = renderPalette(() => people());
  await screen.findByRole('option', { name: 'Recent 1' });
  expect(options()).toEqual(
    ['Recent 1', 'Recent 2', 'Recent 3', 'People', ...filterRows].map((label) => expect.stringContaining(label)),
  );
  await type('?');
  expect(options()).toEqual(['Search archive for "?"']);
  // Outlast the search debounce, which the next input would otherwise cancel.
  await new Promise((resolve) => setTimeout(resolve, 200));
  expect(searches).toEqual([]);
  await type('peo');
  await waitFor(() => expect(options()).toContain('Create person "peo"'));
  expect(screen.queryByRole('option', { name: /Recent/ })).toBeNull();
  expect(searches).toEqual(['peo']);
  await type('');
  await enter();
  expect(opened).toHaveBeenCalledExactlyOnceWith(1);
});

it('creates a person from the typed name and opens their page', async () => {
  const { writes, opened, created, searches } = renderPalette(() => people());
  await type(' Noor Example ');
  await fireEvent.click(await screen.findByRole('option', { name: 'Create person "Noor Example"' }));
  await waitFor(() => expect(created).toHaveBeenCalledOnce());
  expect(searches).toEqual(['Noor Example']);
  expect(writes).toEqual([{ name: 'Noor Example' }]);
  expect(opened).toHaveBeenCalledExactlyOnceWith(9);
  expect(JSON.parse(localStorage.getItem(RECENT_KEY)!)).toEqual([{ id: 9, label: 'Noor Example' }]);
});

it('shows why a person was not created', async () => {
  render(FlashBanner);
  const { opened, created } = renderPalette(
    () => people(),
    () => Response.json({ error: 'invalid_person', message: 'That synthetic name is too long' }, { status: 400 }),
  );
  await type('Noor Example');
  await fireEvent.click(await screen.findByRole('option', { name: 'Create person "Noor Example"' }));
  expect(await screen.findByText('That synthetic name is too long')).toBeTruthy();
  expect(opened).not.toHaveBeenCalled();
  expect(created).not.toHaveBeenCalled();
});

it('says a failed search failed and offers no Create', async () => {
  renderPalette(() => Response.json({ message: 'Synthetic failure' }, { status: 500 }));
  await type('Noor Example');
  const failed = await screen.findByRole('option', { name: "Couldn't search people" });
  expect(failed.getAttribute('aria-disabled')).toBe('true');
  expect(screen.queryByRole('option', { name: /Create person/ })).toBeNull();
  expect(screen.getByRole('option', { name: 'Search archive for "Noor Example"' }).getAttribute('aria-selected')).toBe('true');
});

it('lists the values of a filter being typed, and a picked one becomes a pill', async () => {
  const { searches, filtered, shown } = renderPalette(() => people(person(7, 'Ada Rivers')), undefined, undefined, lists);
  await type('ada tag:inv');
  await screen.findByRole('option', { name: /investor/ });
  expect(options()).toEqual([expect.stringMatching(/investor.*2 people/)]);
  expect(headings()).toEqual(['Tag']);
  expect(searches).toEqual([]);
  await enter();
  expect(pills()).toEqual(['tag:investor']);
  expect(box()).toBe('ada ');
  await screen.findByRole('option', { name: /Ada Rivers/ });
  expect(filtered).toEqual([{ q: 'ada', category: 'investor', limit: '20' }]);
  expect(options()).toEqual([expect.stringContaining('Ada Rivers'), 'Show all in People']);
  await fireEvent.click(showAll()!);
  expect(shown).toHaveBeenCalledExactlyOnceWith(
    expect.objectContaining({ relationshipFacet: 'people', identityQuery: 'ada', directoryCategory: 'investor' }),
  );
});

it('makes pills of typed filters, one of a kind, which Backspace and × take off', async () => {
  localStorage.setItem(RECENT_KEY, JSON.stringify([{ id: 1, label: 'Recent 1' }]));
  const { filtered, opened, ran } = renderPalette(() => people(person(7, 'Ada Rivers')), undefined, undefined, lists);
  await type('tag:old ');
  await type('company:"Example Labs" ');
  await type('tag:investor ');
  expect(pills()).toEqual(['company:Example Labs', 'tag:investor']);
  expect(box()).toBe('');
  await screen.findByRole('option', { name: /Ada Rivers/ });
  expect(filtered.at(-1)).toEqual({ organization: 'Example Labs', category: 'investor', limit: '20' });
  // The filtered people take the place of the recent ones, and Enter opens the first.
  expect(screen.queryByRole('option', { name: /Recent 1/ })).toBeNull();
  expect(screen.getByRole('combobox').getAttribute('placeholder')).toBe('Name…');
  // The directory drops punctuation, so this still lists the filtered people.
  await type('???');
  await waitFor(() => expect(filtered.at(-1)).toMatchObject({ q: '???', category: 'investor' }));
  await type('');
  await key('Backspace');
  expect(pills()).toEqual(['company:Example Labs']);
  await fireEvent.click(screen.getByRole('button', { name: 'Remove company:Example Labs' }));
  expect(pills()).toEqual([]);
  await screen.findByRole('option', { name: /Recent 1/ });
  await type('tag:investor ');
  // No command takes Enter before the people arrive.
  await enter();
  expect(ran).toEqual([]);
  await waitFor(() => expect(screen.getByRole('option', { name: /Ada Rivers/ }).getAttribute('aria-selected')).toBe('true'));
  await enter();
  expect(opened).toHaveBeenCalledExactlyOnceWith(7);
});

it('drops the pills when it closes', async () => {
  const { rerender } = renderPalette(() => people(), undefined, undefined, lists);
  await type('tag:investor ');
  expect(pills()).toEqual(['tag:investor']);
  await rerender({ open: false });
  await rerender({ open: true });
  expect(pills()).toEqual([]);
});

it.each([
  ['group:Board tag:investor ', ['group:Board', 'tag:investor'], ''],
  ['tag: group:Board ', ['group:Board'], 'tag: '],
])('keeps %j in the box until the group list arrives, then makes pills in typed order', async (typed, made, left) => {
  let finish!: (response: Response) => void;
  const loaded = new Promise<Response>((resolve) => (finish = resolve));
  const groupList = vi.fn(() => loaded);
  const { searches } = renderPalette(() => people(), undefined, undefined, { ...lists, '/api/v1/person-groups': groupList });
  await type(typed);
  expect(box()).toBe(typed);
  finish(Response.json({ groups: [{ id: 4, name: 'Board' }] }));
  await waitFor(() => expect(pills()).toEqual(made));
  expect(box()).toBe(left);
  expect(groupList).toHaveBeenCalledOnce();
  expect(searches).not.toContain(typed.trim());
});

it('stays in an open command list while a filter is typed there', async () => {
  renderPalette(() => people(), undefined, [
    { id: 'open-grouping', label: 'Group by…', children: [{ id: 'group:source', label: 'Source' }] },
  ], lists);
  await fireEvent.click(screen.getByRole('option', { name: /^Group by/ }));
  await type('tag:');
  expect(box()).toBe('tag:');
  expect(options()).toEqual([]);
});

it.each([
  ['touch:soon ', /No value matches.*overdue, due, listed or none/],
  ['contacted:recent ', /No value matches.*<30d or >6m/],
  ['tag:zz', /^No value matches$/],
  ['company:Ex', /Couldn't load the values/],
])('says why %j lists no value, without searching for people', async (typed, says) => {
  const { searches } = renderPalette(() => people(person(7, 'Ada Rivers')), undefined, undefined, {
    ...lists,
    '/api/v1/organizations': () => Response.json({}, { status: 500 }),
  });
  await type(typed);
  await waitFor(() => expect(options()[0]).toMatch(says));
  expect(screen.getAllByRole('option')[0]!.getAttribute('aria-disabled')).toBe('true');
  expect(options()).toEqual([expect.stringMatching(says)]);
  expect(searches).toEqual([]);
});

it('picks the exact value on Enter, though 20 longer ones sort before it', async () => {
  const names = [...Array.from({ length: 20 }, (_, index) => `angel ${index} investor`), 'investor'];
  renderPalette(() => people(), undefined, undefined, {
    '/api/v1/people/categories': () => Response.json({ categories: names.map((value) => ({ value, person_count: 1 })) }),
  });
  await type('tag:investor');
  await screen.findByRole('option', { name: /angel 0 investor/ });
  await enter();
  expect(pills()).toEqual(['tag:investor']);
});

it.each([
  ['group:Boa ', 'Board'],
  ['touch:ove ', 'Overdue'],
  ['contacted:>6 ', 'More than 6 months ago'],
])('says %j made no pill above the values that partly match it', async (typed, value) => {
  const { searches } = renderPalette(() => people(), undefined, undefined, lists);
  await type(typed);
  await screen.findByRole('option', { name: value });
  expect(options()).toEqual([expect.stringMatching(/^No value matches/), value]);
  expect(pills()).toEqual([]);
  await enter();
  expect(pills()).toHaveLength(1);
  expect(searches).not.toContain(typed.trim());
});

it('counts last contact from the UTC date, and Show all keeps the day that was searched', async () => {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(new Date('2026-12-03T00:30:00Z'));
  vi.stubEnv('TZ', 'America/Los_Angeles');
  try {
    const { filtered, shown } = renderPalette(() => people(person(7, 'Ada Rivers')));
    await type('contacted:<1d ');
    await waitFor(() => expect(filtered.at(-1)).toMatchObject({ last_contact_after: '2026-12-02T00:00:00Z' }));
    await screen.findByRole('option', { name: /Ada Rivers/ });
    // The palette stays open past UTC midnight.
    vi.setSystemTime(new Date('2026-12-04T00:30:00Z'));
    await fireEvent.click(showAll()!);
    expect(shown).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ directoryLastContactAfter: '2026-12-02' }));
  } finally {
    vi.unstubAllEnvs();
    vi.useRealTimers();
  }
});

it('lists 20 values at most, and keeps earlier ones disabled until the new ones arrive', async () => {
  // The tag request has no limit, so the cap is the palette's own.
  const categories = Array.from({ length: 25 }, (_, index) => ({ value: `Example ${index}`, person_count: 1 }));
  const tagList = vi.fn()
    .mockReturnValueOnce(Response.json({ categories }))
    .mockReturnValue(new Promise<Response>(() => {}));
  const { ran } = renderPalette(() => people(), undefined, undefined, { '/api/v1/people/categories': tagList });
  await type('tag:Ex');
  await screen.findByRole('option', { name: /^Example 0 / });
  expect(screen.getAllByRole('option', { name: /^Example / })).toHaveLength(20);
  await type('tag:Exa');
  expect(screen.getByRole('option', { name: /^Example 0 / }).getAttribute('aria-disabled')).toBe('true');
  await enter();
  expect(pills()).toEqual([]);
  expect(ran).toEqual([]);
});

it('says nobody matches the filters, and offers no Create or Show all', async () => {
  const { ran } = renderPalette(() => people(), undefined, undefined, lists);
  await type('tag:investor People');
  const nobody = await screen.findByRole('option', { name: 'No person matches the filters' });
  expect(nobody.getAttribute('aria-disabled')).toBe('true');
  expect(options()).toEqual(['No person matches the filters']);
  await enter();
  expect(ran).toEqual([]);
});

it.each(['touch:overdue ', 'ada@example.com', '+1 (202) 555-0123'])(
  'offers no Show all for %j, which the People list cannot search',
  async (typed) => {
    // The shared stub reads `q`, which an address search does not send.
    renderPalette(() => people(person(7, 'Ada Rivers')));
    await type(typed);
    await screen.findByRole('option', { name: /Ada Rivers/ });
    expect(showAll()).toBeNull();
  },
);

it("offers a row for each filter, which types its name without running an app command", async () => {
  const { ran } = renderPalette(() => people(), undefined, undefined, lists);
  await type('filter people');
  expect(options().slice(0, 5)).toEqual(filterRows.map((label) => expect.stringContaining(label)));
  expect(headings()[0]).toBe('Filter people');
  await fireEvent.click(screen.getByRole('option', { name: /^Tag/ }));
  expect(box()).toBe('tag:');
  await screen.findByRole('option', { name: /mentor/ });
  expect(ran).toEqual([]);
});
