import { MEDIA } from '@kenn-io/kit-ui';
import { fireEvent, render, screen, within } from '@testing-library/svelte';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import type { PersonGroup, PlacedPerson } from '../../api/generated/models';
import MapWorkspace from './MapWorkspace.svelte';
import { placed } from './people.test-support';

vi.mock('./MapCanvas.svelte', () => import('./MapCanvas.test-support.svelte'));

const people = [
  placed(1, 'Ana Example', -9.14, 38.72, {
    address: 'Rua Example 1, Alfama, Lisboa', matched_place: 'Lisbon, Portugal', organizations: ['Harbour Labs']
  }),
  placed(2, 'Bo Sample', -9.14, 38.72, { matched_place: 'Lisbon, Portugal', days_overdue: 12 }),
  placed(3, '', 178.44, -18.14, { address: '1 Example Road, Suva', pin_source: 'saved_point' }),
];

function setup(
  props: { query?: string; chosen?: number[] } = {},
  respond: (request: Request) => Response | Promise<Response> = () => Response.json({ people }),
) {
  const handlers = { onOpenPerson: vi.fn(), onShowEveryone: vi.fn() };
  const client = createAPIClient(async (input) => respond(input as Request));
  const view = render(MapWorkspace, { client, query: '', chosen: [], ...handlers, ...props });
  return { ...handlers, ...view };
}

const status = (text: string) => screen.findByText(text, { selector: '[role="status"]' });
const canvas = () => screen.getByRole('region', { name: 'World map' });
const press = (name: string) => fireEvent.click(screen.getByRole('button', { name }));
const names = (list: HTMLElement) => [...list.querySelectorAll('.row__name')].map((name) => name.textContent);
const spoken = () => screen.getByRole('status', { name: 'Selection status' }).textContent;
const menu = async () => {
  await press('Select');
  return screen.getByRole('menu', { name: 'Select' });
};

describe('MapWorkspace', () => {
  beforeEach(() => vi.stubGlobal('fetch', async () => Response.json({ type: 'FeatureCollection', features: [] })));

  it('counts the people in view, offers to fit them when there are none, and keeps the view', async () => {
    setup();
    expect(screen.getByRole('status').textContent).toBe('Loading people…');
    await status('3 in view, of 3 on the map');

    await press('Look at Lisbon');
    await status('2 in view, of 3 on the map');
    expect(localStorage.getItem('msgvault.map.view')).toBe('[-9,38.7,6]');

    await press('Look at open sea');
    await status('No one in view');
    const [, fit] = screen.getAllByRole('button', { name: 'Fit all' });
    await fireEvent.click(fit!);
    expect(canvas().textContent).toContain('fit 1,2,3');
    // The status line's button goes once someone is in view, so focus moves to the header's.
    expect(document.activeElement).toBe(screen.getAllByRole('button', { name: 'Fit all' })[0]);
  });

  it('opens at the saved view unless a link chose people', async () => {
    localStorage.setItem('msgvault.map.view', '[-9,38.7,6]');
    const saved = setup();
    await status('3 in view, of 3 on the map');
    expect(canvas().dataset.camera).toBe('[-9,38.7,6]');
    saved.unmount();

    const { onShowEveryone } = setup({ chosen: [1, 3] });
    await status('2 in view, of 2 on the map');
    expect(canvas().dataset.camera).toBe('null');
    expect(screen.getByText('2 chosen people')).toBeTruthy();
    await press('Stop showing only 2 chosen people');
    expect(onShowEveryone).toHaveBeenCalledOnce();
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Fit all' }));
  });

  it.each([
    [{ query: 'harbour' }, '1 in view, of 1 on the map'],
    [{ query: 'lisbon' }, '2 in view, of 2 on the map'],
    [{ query: 'alfama' }, '1 in view, of 1 on the map'],
    [{ query: 'nowhere' }, 'No one matches “nowhere”'],
    [{ chosen: [99] }, 'None of the chosen people are on the map'],
  ])('says what %o leaves on the map', async (props, expected) => {
    setup(props);
    expect(await status(expected)).toBeTruthy();
  });

  it('names someone saved nearer a pole than the map reaches by their own coordinates', async () => {
    setup({ query: '89, 12' }, () => Response.json({ people: [placed(4, 'Pole Example', 12, 89)] }));
    expect(await status('No one in view')).toBeTruthy();
  });

  it('lists people in view, overdue first, and shows the chosen one on the map', async () => {
    const { onOpenPerson } = setup();
    await status('3 in view, of 3 on the map');

    await press('Look at Lisbon');
    await press('People in view');
    const list = screen.getByRole('complementary', { name: 'People in view' });
    expect(names(list)).toEqual(['Bo Sample', 'Ana Example']);
    expect(list.textContent).toContain('Overdue by 12 days');
    await fireEvent.click(within(list).getByText('Ana Example'));
    expect(canvas().textContent).toContain('show 1');
    expect(onOpenPerson).not.toHaveBeenCalled();

    await press('Open from the map');
    expect(onOpenPerson).toHaveBeenCalledWith(1);
  });

  it('lists everyone and opens them directly in a browser that cannot draw the map', async () => {
    const { onOpenPerson } = setup();
    await status('3 in view, of 3 on the map');

    await press('Look at Lisbon');
    await press('Lose WebGL');
    await status("This browser can't draw the map, which needs WebGL");
    expect(screen.queryByRole('button', { name: 'Fit all' })).toBeNull();
    const list = screen.getByRole('complementary', { name: 'People' });
    expect(names(list)).toEqual(['Bo Sample', 'Ana Example', 'Person 3']);
    await fireEvent.click(within(list).getByText('Bo Sample'));
    expect(onOpenPerson).toHaveBeenCalledWith(2);
  });

  it('moves focus to the list when the chip goes from a page that cannot draw the map', async () => {
    const { onShowEveryone } = setup({ chosen: [1, 3] });
    await status('2 in view, of 2 on the map');
    await press('Lose WebGL');
    await press('Stop showing only 2 chosen people');
    expect(onShowEveryone).toHaveBeenCalledOnce();
    const list = screen.getByRole('complementary', { name: 'People' });
    expect(list.contains(document.activeElement)).toBe(true);
  });

  it('adds each shape to a selection that outlasts the filter, lists it and clears it', async () => {
    const { rerender } = setup();
    await status('3 in view, of 3 on the map');
    expect(spoken()).toBe('0 selected');

    await press('Draw round Lisbon');
    await press('Draw round Ana and Suva');
    expect(spoken()).toBe('3 selected');
    expect(canvas().dataset.selected).toBe('1,2,3');

    await rerender({ query: 'harbour' });
    expect(spoken()).toBe('3 selected (2 hidden by filter)');
    expect(canvas().dataset.selected).toBe('1,2,3');
    await press('Selected people');
    const list = screen.getByRole('complementary', { name: '3 selected' });
    expect(names(list)).toEqual(['Bo Sample', 'Ana Example', 'Person 3']);
    await press('Zoom to selection');
    expect(canvas().textContent).toContain('fit 1,2,3 to 12');

    screen.getByRole('button', { name: 'Clear selection' }).focus();
    await press('Clear selection');
    expect(spoken()).toBe('0 selected');
    expect(screen.queryByRole('button', { name: 'Zoom to selection' })).toBeNull();
    expect(screen.getByRole('complementary', { name: 'People in view' })).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Fit all' }));
  });

  it('selects everyone in view from the Select menu, and turns the lasso on there', async () => {
    setup();
    await status('3 in view, of 3 on the map');
    await press('Look at Lisbon');
    await fireEvent.click(within(await menu()).getByRole('menuitem', { name: 'All in view' }));
    expect(spoken()).toBe('2 selected');

    await fireEvent.click(within(await menu()).getByRole('menuitemcheckbox', { name: 'Lasso select' }));
    expect(canvas().dataset.lasso).toBe('true');
    const lasso = within(await menu()).getByRole('menuitemcheckbox', { name: 'Lasso select' });
    expect(lasso.getAttribute('aria-checked')).toBe('true');

    await press('Look at open sea');
    const all = screen.getByRole('menuitem', { name: 'All in view' });
    expect(all.getAttribute('aria-disabled')).toBe('true');
  });

  it('offers only All in view on a touch screen', async () => {
    const original = window.matchMedia;
    const media = vi.spyOn(window, 'matchMedia').mockImplementation((query) => ({ ...original(query), matches: query === MEDIA.touch }));
    setup();
    await status('3 in view, of 3 on the map');
    const items = [...(await menu()).querySelectorAll('[role^="menuitem"]')];
    expect(items.map((item) => item.textContent?.trim())).toEqual(['All in view']);
    media.mockRestore();
  });

  it('says how to place a person when no one is on the map', async () => {
    setup({}, () => Response.json({ people: [] }));
    expect(await screen.findByText('No one is on the map yet')).toBeTruthy();
    expect(screen.getByText(/add an address with a town/)).toBeTruthy();
    expect(screen.queryByRole('button')).toBeNull();
  });

  it('offers to try again when the people cannot be loaded or the map breaks', async () => {
    let failing = true;
    setup({}, () => (failing ? Response.json({ message: 'No archive' }, { status: 500 }) : Response.json({ people })));
    expect(await screen.findByText('Error code: 500')).toBeTruthy();
    expect(screen.getByText("Can't load the map")).toBeTruthy();

    failing = false;
    await press('Try again');
    await status('3 in view, of 3 on the map');

    await press('Break the map');
    expect(await screen.findByText("Can't load the map")).toBeTruthy();
    expect(screen.queryByRole('region', { name: 'World map' })).toBeNull();
    await press('Try again');
    await status('3 in view, of 3 on the map');
  });
});

const group = (id: number, name: string): PersonGroup => ({
  id, name, icon: 'users', position: id, member_count: 0, created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
});
const from = (first: number, last: number) => Array.from({ length: last - first + 1 }, (_, index) => first + index);
/** This many people in Lisbon. */
const crowd = (size: number) => from(1, size).map((id) => placed(id, `Crowd ${id}`, -9.14, 38.72));

type Answer = (path: string, ids: number[]) => Response | Promise<Response> | undefined;

/** A daemon with these people and groups, which takes every write unless `answer` says otherwise. */
function daemon({ listed = people, groups = [group(7, 'Investors'), group(8, 'Lisbon')], answer = (() => undefined) as Answer } = {}) {
  const server = {
    listed: listed as PlacedPerson[],
    groups,
    /** Each write's path below /api/v1/person-groups, and what it was sent. */
    writes: [] as [string, unknown][],
    reads: 0,
    respond: async (request: Request): Promise<Response> => {
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/map/people') return Response.json({ people: server.listed });
      const rest = path.replace('/api/v1/person-groups', '');
      if (request.method === 'GET') {
        server.reads++;
        return (await answer('read', [])) ?? Response.json({ groups: server.groups });
      }
      const body = await request.json() as { name?: string; person_ids?: number[] };
      server.writes.push([rest, body]);
      const other = await answer(rest, body.person_ids ?? []);
      if (other) return other;
      if (rest === '') {
        const made = group(9, body.name!);
        server.groups = [...server.groups, made];
        return Response.json(made, { status: 201 });
      }
      return Response.json(rest.endsWith('/remove') ? { removed_person_ids: body.person_ids } : { added_person_ids: body.person_ids });
    },
  };
  return server;
}

const refuse = (status: number, error: string) => Response.json({ error, message: 'Refused.' }, { status });

describe('MapWorkspace: Add to group', () => {
  beforeEach(() => vi.stubGlobal('fetch', async () => Response.json({ type: 'FeatureCollection', features: [] })));

  /** The map with these people, all selected. */
  async function selectEveryone(server: ReturnType<typeof daemon>) {
    const view = setup({}, server.respond);
    await status(`${server.listed.length} in view, of ${server.listed.length} on the map`);
    await fireEvent.click(within(await menu()).getByRole('menuitem', { name: 'All in view' }));
    return view;
  }

  /** Opens the list in the open dialog and returns its search field. */
  async function openList() {
    await fireEvent.click(within(screen.getByRole('dialog', { name: 'Add to group' })).getByRole('button', { name: /^Find or create a group/ }));
    return screen.getByRole('combobox', { name: 'Find or create a group' });
  }

  const choose = async (name: string) => fireEvent.click(await screen.findByRole('option', { name }));

  /** Until the groups are read again after a write, the dialog stays busy and a press of Undo does nothing. */
  const idle = () => vi.waitFor(() => expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Close' }).disabled).toBe(false));

  it('adds everyone selected, hidden ones too, and Undo takes out only those it added', async () => {
    const server = daemon({ answer: (path) => path === '/8/members' ? Response.json({ added_person_ids: [3] }) : undefined });
    const { rerender } = await selectEveryone(server);
    await rerender({ query: 'harbour' });
    await press('Add to group');
    const dialog = screen.getByRole('dialog', { name: 'Add to group' });
    expect(within(dialog).getByText('3 selected (2 hidden by filter)')).toBeTruthy();
    // No touch keyboard comes up until the field is used.
    expect(document.activeElement).toBe(within(dialog).getByRole('button', { name: 'Find or create a group' }));

    await openList();
    await choose('Lisbon');
    expect(await screen.findByText('Added 1 person to Lisbon (2 were already in it)')).toBeTruthy();
    expect(screen.getByRole('dialog', { name: 'Add to group' })).toBe(dialog);

    await idle();
    await press('Undo');
    expect(await within(dialog).findByText('Removed 1 person from Lisbon')).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull();
    expect(server.writes).toEqual([
      ['/8/members', { person_ids: [1, 2, 3] }],
      ['/8/members/remove', { person_ids: [3] }],
    ]);
    expect(spoken()).toBe('3 selected (2 hidden by filter)');
  });

  it.each([
    [from(1, 2), 'Added 2 people to Lisbon (1 was already in it)', true],
    [[], '3 people are already in Lisbon', false],
  ])('says how many joined when %j did', async (added, message, undoable) => {
    await selectEveryone(daemon({ answer: (path) => path === '/8/members' ? Response.json({ added_person_ids: added }) : undefined }));
    await press('Add to group');
    await openList();
    await choose('Lisbon');
    expect(await screen.findByText(message)).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Undo' }) !== null).toBe(undoable);
  });

  it('adds only the person whose card asked', async () => {
    const server = daemon({ answer: (path) => path === '/8/members' ? Response.json({ added_person_ids: [] }) : undefined });
    setup({}, server.respond);
    await status('3 in view, of 3 on the map');
    await press('Add from the card');
    expect(within(screen.getByRole('dialog', { name: 'Add to group' })).getByText('Ana Example')).toBeTruthy();
    await openList();
    await choose('Lisbon');
    expect(await screen.findByText('1 person is already in Lisbon')).toBeTruthy();
    expect(server.writes).toEqual([['/8/members', { person_ids: [1] }]]);
  });

  it('makes a group by keyboard, and adds to it again after Undo without making it twice', async () => {
    const server = daemon({ groups: [] });
    await selectEveryone(server);
    await press('Add to group');
    const field = await openList();
    expect(await screen.findByText('Type a name for a new group')).toBeTruthy();
    await fireEvent.input(field, { target: { value: 'Lisbon' } });
    expect(screen.getByRole('option', { name: 'Create group "Lisbon"' })).toBeTruthy();
    await fireEvent.keyDown(field, { key: 'Enter' });
    expect(await screen.findByText('Added 3 people to Lisbon')).toBeTruthy();

    // The new group is listed before Undo, which reads the list again itself.
    const reopened = await openList();
    expect(await screen.findByRole('option', { name: 'Lisbon' })).toBeTruthy();
    await fireEvent.keyDown(reopened, { key: 'Escape' });
    await press('Undo');
    await screen.findByText('Removed 3 people from Lisbon');

    await openList();
    await choose('Lisbon');
    expect(await screen.findByText('Added 3 people to Lisbon')).toBeTruthy();
    expect(server.writes).toEqual([
      ['', { name: 'Lisbon' }],
      ['/9/members', { person_ids: [1, 2, 3] }],
      ['/9/members/remove', { person_ids: [1, 2, 3] }],
      ['/9/members', { person_ids: [1, 2, 3] }],
    ]);
  });

  it.each([
    ['Lisbon', 'Lis', [group(7, 'Investors'), group(8, 'Lisbon')]],
    // Only the rank that drops accents puts this one first.
    ['Lisbón', 'lisbon', [group(7, 'Lisbón friends'), group(8, 'Lisbón')]],
    // Typed as an e and a combining accent, which some keyboards and a paste send.
    ['Café', 'Cafe\u0301', [group(7, 'Cafe'), group(8, 'Café')]],
    // Both match the filter, which takes ß for ss and drops accents, and the server takes STRASSE for Straße.
    ['Straße', 'STRASSE', [group(7, 'Stráße'), group(8, 'Straße')]],
    // The capital ẞ is already upper case, and reads as ss all the same.
    ['STRAẞE', 'strasse', [group(7, 'Stráße'), group(8, 'STRAẞE')]],
  ])('takes %s on Enter after "%s"', async (taken, typed, groups) => {
    const server = daemon({ groups });
    await selectEveryone(server);
    await press('Add to group');
    const field = await openList();
    await screen.findByRole('option', { name: taken });
    await fireEvent.input(field, { target: { value: typed } });
    await fireEvent.keyDown(field, { key: 'Enter' });
    expect(await screen.findByText(`Added 3 people to ${taken}`)).toBeTruthy();
    expect(server.writes).toEqual([['/8/members', { person_ids: [1, 2, 3] }]]);
  });

  it.each([
    [500, true],
    [501, false],
  ])('offers to add %i selected people: %s', async (size, offered) => {
    const server = daemon({ listed: crowd(size) });
    await selectEveryone(server);
    const limit = 'Select up to 500 people to add them to a group.';
    expect(screen.queryByRole('button', { name: 'Add to group' }) !== null).toBe(offered);
    expect(screen.queryByText(limit) !== null).toBe(!offered);
    expect(spoken()).toBe(offered ? `${size} selected` : `${size} selected. ${limit}`);
    expect(server.reads).toBe(0);
  });

  it.each([
    ['/8/members', 404, 'person_group_not_found', 'This group no longer exists.'],
    ['/8/members', 500, 'internal_error', "Couldn't add to the group."],
    ['', 409, 'person_group_name_taken', 'A group with this name exists. Choose it from the list.'],
    ['', 500, 'internal_error', "Couldn't create the group."],
    ['/9/members', 500, 'internal_error', "Created Porto. Couldn't add to the group."],
    ['/9/members', 404, 'person_profile_not_found', 'Created Porto. No one was added: a person was deleted or merged.'],
  ])('keeps the selection when %j answers %i %s', async (refused, code, error, message) => {
    const server = daemon({ answer: (path) => {
      if (path !== refused) return undefined;
      if (error === 'person_group_not_found') server.groups = [group(7, 'Investors')];
      if (error === 'person_group_name_taken') server.groups = [...server.groups, group(9, 'Porto')];
      return refuse(code, error);
    } });
    await selectEveryone(server);
    await press('Add to group');
    const field = await openList();
    await screen.findByRole('option', { name: 'Lisbon' });
    if (refused === '/8/members') await choose('Lisbon');
    else {
      await fireEvent.input(field, { target: { value: 'Porto' } });
      await choose('Create group "Porto"');
    }
    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toContain(message);
    // Only a group this try made is reported as made.
    expect(alert.textContent?.includes('Created')).toBe(refused === '/9/members');
    expect(screen.getByRole('dialog', { name: 'Add to group' })).toBeTruthy();
    expect(spoken()).toBe('3 selected');
    await vi.waitFor(() => expect(server.reads).toBe(2));
    expect(server.writes).toHaveLength(refused === '/9/members' ? 2 : 1);
  });

  it('drops a person who is gone, and adds the rest on the next try', async () => {
    let gone = true;
    const server = daemon({ answer: (path) => {
      if (path !== '/8/members' || !gone) return undefined;
      gone = false;
      server.listed = people.slice(0, 2);
      return refuse(404, 'person_profile_not_found');
    } });
    await selectEveryone(server);
    await press('Add to group');
    await openList();
    await choose('Lisbon');
    expect((await screen.findByRole('alert')).textContent).toContain('No one was added: a person was deleted or merged.');
    await vi.waitFor(() => expect(spoken()).toBe('2 selected'));

    await openList();
    await choose('Lisbon');
    expect(await screen.findByText('Added 2 people to Lisbon')).toBeTruthy();
    expect(server.writes.map(([, body]) => body)).toEqual([{ person_ids: [1, 2, 3] }, { person_ids: [1, 2] }]);
  });

  it('sends nothing more for a card whose person is gone', async () => {
    const server = daemon({ answer: (path) => {
      if (path !== '/8/members') return undefined;
      server.listed = people.slice(1);
      return refuse(404, 'person_profile_not_found');
    } });
    setup({}, server.respond);
    await status('3 in view, of 3 on the map');
    await press('Add from the card');
    await openList();
    await choose('Lisbon');
    expect((await screen.findByRole('alert')).textContent).toContain('No one was added: a person was deleted or merged.');
    const dialog = screen.getByRole('dialog', { name: 'Add to group' });
    const field = within(dialog).getByRole<HTMLButtonElement>('button', { name: /^Find or create a group/ });
    await vi.waitFor(() => expect(field.disabled).toBe(true));
    expect(within(dialog).getByText('Ana Example')).toBeTruthy();
    expect(server.writes).toHaveLength(1);
  });

  it('offers to read the groups again when they cannot be read', async () => {
    let failing = true;
    await selectEveryone(daemon({ answer: (path) => path === 'read' && failing ? refuse(500, 'internal_error') : undefined }));
    await press('Add to group');
    await openList();
    expect((await screen.findByRole('alert')).textContent).toContain("Couldn't load groups.");
    failing = false;
    await press('Retry');
    expect(await screen.findByRole('option', { name: 'Lisbon' })).toBeTruthy();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('offers nothing to choose while it saves', async () => {
    let answer!: (response: Response) => void;
    const held = new Promise<Response>((resolve) => (answer = resolve));
    const server = daemon({ answer: (path) => path === '/8/members' ? held : undefined });
    await selectEveryone(server);
    await press('Add to group');
    await openList();
    await choose('Lisbon');
    expect(screen.getByRole('button', { name: 'Find or create a group: Adding…' })).toBeTruthy();
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Close' }).disabled).toBe(true);
    await openList();
    expect(screen.queryAllByRole('option')).toEqual([]);
    expect(document.querySelector('.kit-typeahead__status')?.textContent).toBe('Adding…');
    answer(Response.json({ added_person_ids: [1, 2, 3] }));
    expect(await screen.findByText('Added 3 people to Lisbon')).toBeTruthy();
  });

  it('lets no older read of the groups bring back a deleted one', async () => {
    let release!: () => void;
    const held = new Promise<void>((resolve) => (release = resolve));
    const server = daemon({ answer: (path) => {
      // The read after the addition answers late, with the groups as they were when it was asked.
      if (path === 'read' && server.reads === 2) {
        const asked = Response.json({ groups: server.groups });
        return held.then(() => asked);
      }
      return path.endsWith('/remove') ? refuse(404, 'person_group_not_found') : undefined;
    } });
    await selectEveryone(server);
    await press('Add to group');
    await openList();
    await choose('Lisbon');
    await screen.findByText('Added 3 people to Lisbon');
    // Deleted elsewhere. Undo, pressed while that read is out, must not start another.
    server.groups = [group(7, 'Investors')];
    await press('Undo');
    await new Promise((resolve) => setTimeout(resolve));
    expect(server.writes).toHaveLength(1);
    release();
    await idle();
    await press('Undo');
    await screen.findByText('The group Lisbon no longer exists.');
    await openList();
    await screen.findByRole('option', { name: 'Investors' });
    expect(screen.queryByRole('option', { name: 'Lisbon' })).toBeNull();
  });

  it('keeps every Undo, and the oldest takes out only its own people from its own group', async () => {
    const groups = [group(1, 'Group 1'), group(2, 'Group 2')];
    const server = daemon({ groups, answer: (path) => path === '/1/members' ? Response.json({ added_person_ids: [1] }) : undefined });
    await selectEveryone(server);
    await press('Add to group');
    for (const { name } of groups) {
      await openList();
      await choose(name);
      await screen.findByText(new RegExp(`^Added .* to ${name}\\b`));
    }
    const undos = screen.getAllByRole('button', { name: 'Undo' });
    expect(undos).toHaveLength(2);

    // The newest is first.
    await idle();
    await fireEvent.click(undos[1]!);
    expect(await screen.findByText('Removed 1 person from Group 1')).toBeTruthy();
    expect(server.writes.at(-1)).toEqual(['/1/members/remove', { person_ids: [1] }]);
    expect(screen.getAllByRole('button', { name: 'Undo' })).toHaveLength(1);
  });

  /** Adds everyone to Lisbon and presses Undo, which the daemon refuses once. */
  async function undoRefused(code: number, error: string) {
    let failing = true;
    const server = daemon({ answer: (path) => {
      if (!path.endsWith('/remove')) return undefined;
      if (!failing) return Response.json({ removed_person_ids: [] });
      failing = false;
      if (error === 'person_group_not_found') server.groups = [group(7, 'Investors')];
      return refuse(code, error);
    } });
    await selectEveryone(server);
    await press('Add to group');
    await openList();
    await choose('Lisbon');
    await screen.findByRole('button', { name: 'Undo' });
    await idle();
    await press('Undo');
    return server;
  }

  it('names the group when Undo fails, and sends the same people on the next try', async () => {
    const server = await undoRefused(500, 'internal_error');
    expect((await screen.findByRole('alert')).textContent).toContain("Couldn't undo adding to Lisbon.");
    await idle();
    await press('Undo');
    expect(await screen.findByText('No one was removed from Lisbon')).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull();
    expect(server.writes.slice(1)).toEqual([
      ['/8/members/remove', { person_ids: [1, 2, 3] }],
      ['/8/members/remove', { person_ids: [1, 2, 3] }],
    ]);
  });

  it('offers neither a second Undo nor the group itself when the group is gone', async () => {
    await undoRefused(404, 'person_group_not_found');
    expect(await screen.findByText('The group Lisbon no longer exists.')).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull();
    await openList();
    await screen.findByRole('option', { name: 'Investors' });
    expect(screen.queryByRole('option', { name: 'Lisbon' })).toBeNull();
  });
});
