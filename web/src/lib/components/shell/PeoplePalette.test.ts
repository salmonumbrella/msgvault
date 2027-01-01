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
) {
  const searches: string[] = [];
  const writes: unknown[] = [];
  const client = createAPIClient(async (input) => {
    const request = requestOf(input);
    const path = pathOf(request);
    if (path === '/api/v1/people/directory') {
      const query = new URL(request.url).searchParams.get('q')!;
      searches.push(query);
      return answer(query);
    }
    if (path === '/api/v1/people/create') {
      writes.push(await request.json());
      return create();
    }
    throw new Error(`unexpected ${request.method} ${path}`);
  });
  const opened = vi.fn();
  const created = vi.fn();
  const asked = vi.fn();
  const ran: string[] = [];
  render(PeoplePalette, {
    open: true,
    client,
    recentPeople: new RecentPeople(),
    onopenperson: opened,
    oncreated: created,
    onask: asked,
    commands,
    fallbacks: (query: string) => [{ id: 'search:archive', label: `Search archive for "${query}"`, section: 'Search' }],
    onrun: (command: PaletteCommand) => ran.push(command.id),
  });
  return { searches, writes, opened, created, asked, ran };
}

const people = (...rows: ReturnType<typeof person>[]) => Response.json({ people: rows });
const type = (value: string) => fireEvent.input(screen.getByRole('combobox'), { target: { value } });
const enter = () => fireEvent.keyDown(screen.getByRole('combobox'), { key: 'Enter' });
const options = () => screen.queryAllByRole('option').map((option) => option.textContent!.replace(/\s+/g, ' ').trim());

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
    'Search archive for "ada"',
    'Ask about "ada"',
    'Create person "ada"',
  ]);
  const headings = [...document.querySelectorAll('.kit-command-palette__section')];
  expect(headings.map((heading) => heading.textContent!.trim())).toEqual(['People', 'Search', 'Ask', 'Create']);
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
  expect(options()).toEqual(['Recent 1', 'Recent 2', 'Recent 3', 'People'].map((label) => expect.stringContaining(label)));
  await type('!');
  expect(options()).toEqual(['Search archive for "!"']);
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

it('lists only the question after `?`, searches no people, and Enter asks it', async () => {
  const { asked, searches, ran } = renderPalette(() => people(), undefined, [
    { id: 'view:1', label: 'Ask ? who climbs', section: 'Saved views' },
  ]);
  await type(' ?  who climbs ');
  expect(options()).toEqual(['Ask about "who climbs"']);
  // Outlast the search debounce.
  await new Promise((resolve) => setTimeout(resolve, 200));
  expect(searches).toEqual([]);
  await enter();
  expect(asked).toHaveBeenCalledExactlyOnceWith('who climbs');
  expect(ran).toEqual([]);
});

it('keeps an open command list while a question is typed in it', async () => {
  renderPalette(() => people(), undefined, [
    { id: 'open-grouping', label: 'Group by…', children: [{ id: 'group:people', label: 'People' }] },
  ]);
  await fireEvent.click(screen.getByRole('option', { name: 'Group by…' }));
  await type('? who climbs');
  expect(screen.getByRole<HTMLInputElement>('combobox').value).toBe('? who climbs');
  expect(screen.getByRole('listbox', { name: 'Group by…' })).toBeTruthy();
});

it('says a question is too short to ask, and Enter does nothing', async () => {
  const { asked, ran } = renderPalette(() => people());
  for (const typed of ['?', '? ab']) {
    await type(typed);
    expect(options()).toEqual(['Type 3 or more letters to ask']);
    expect(screen.getByRole('option').getAttribute('aria-disabled')).toBe('true');
    await enter();
  }
  expect(asked).not.toHaveBeenCalled();
  expect(ran).toEqual([]);
  expect(screen.getByRole('combobox')).toBeTruthy();
});

it('offers to ask text without `?` between Search archive and Create, and asks only when chosen', async () => {
  const { asked, ran } = renderPalette(() => people());
  await type('Noor Example');
  await screen.findByRole('option', { name: /Create person/ });
  expect(options()).toEqual(['Search archive for "Noor Example"', 'Ask about "Noor Example"', 'Create person "Noor Example"']);
  expect(screen.getByRole('option', { name: /Search archive/ }).getAttribute('aria-selected')).toBe('true');
  await fireEvent.click(screen.getByRole('option', { name: 'Ask about "Noor Example"' }));
  expect(asked).toHaveBeenCalledExactlyOnceWith('Noor Example');
  expect(ran).toEqual([]);
});
