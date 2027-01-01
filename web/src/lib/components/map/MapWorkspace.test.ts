import { fireEvent, render, screen, within } from '@testing-library/svelte';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import MapWorkspace from './MapWorkspace.svelte';
import { placed } from './people.test-support';

vi.mock('./MapCanvas.svelte', () => import('./MapCanvas.test-support.svelte'));
vi.mock('./PinMap.svelte', () => import('./PinMap.test-support.svelte'));

const people = [
  placed(1, 'Ana Example', -9.14, 38.72, {
    address: 'Rua Example 1, Alfama, Lisboa', matched_place: 'Lisbon, Portugal', organizations: ['Harbour Labs']
  }),
  placed(2, 'Bo Sample', -9.14, 38.72, { matched_place: 'Lisbon, Portugal', days_overdue: 12 }),
  placed(3, '', 178.44, -18.14, { address: '1 Example Road, Suva', pin_source: 'saved_point' }),
];

function setup(props: { query?: string; chosen?: number[] } = {}, respond: (request: Request) => Response = () => Response.json({ people, unplaced: [] })) {
  const handlers = { onOpenPerson: vi.fn(), onShowEveryone: vi.fn() };
  const client = createAPIClient(async (input) => respond(input as Request));
  const view = render(MapWorkspace, { client, query: '', chosen: [], ...handlers, ...props });
  return { ...handlers, ...view };
}

const status = (text: string) => screen.findByText(text, { selector: '[role="status"]' });
const canvas = () => screen.getByRole('region', { name: 'World map' });
const press = (name: string) => fireEvent.click(screen.getByRole('button', { name }));
const names = (list: HTMLElement) => [...list.querySelectorAll('.row__name')].map((name) => name.textContent);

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
    [{ query: 'nowhere' }, 'No one on the map matches “nowhere”'],
    [{ chosen: [99] }, 'None of the chosen people are on the map'],
  ])('says what %o leaves on the map', async (props, expected) => {
    setup(props);
    expect(await status(expected)).toBeTruthy();
  });

  it('names someone saved nearer a pole than the map reaches by their own coordinates', async () => {
    setup({ query: '89, 12' }, () => Response.json({ people: [placed(4, 'Pole Example', 12, 89)], unplaced: [] }));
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

  it('says how to place a person when no one is on the map', async () => {
    setup({}, () => Response.json({ people: [], unplaced: [] }));
    expect(await screen.findByText('No one is on the map yet')).toBeTruthy();
    expect(screen.getByText(/add an address with a town/)).toBeTruthy();
    expect(screen.queryByRole('button')).toBeNull();
  });

  it('offers to try again when the people cannot be loaded or the map breaks', async () => {
    let failing = true;
    setup({}, () => (failing ? Response.json({ message: 'No archive' }, { status: 500 }) : Response.json({ people, unplaced: [] })));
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

  const unplaced = [
    { id: 7, display_name: 'Sam Example', address: '14 Example Row, Nowhere', reason: 'town_not_found' },
    { id: 8, display_name: '', address: 'PO Box 3', reason: 'no_town' },
  ];

  it.each([
    [{}, '2 not on the map'],
    [{ query: 'nowhere' }, '1 not on the map'],
    [{ chosen: [1, 8] }, '1 not on the map'],
  ])('counts the people %o leaves off the map', async (props, expected) => {
    setup(props, () => Response.json({ people, unplaced }));
    expect(await screen.findByRole('button', { name: expected })).toBeTruthy();
  });

  it('lists who is not on the map and why, even with nobody placed', async () => {
    setup({}, () => Response.json({ people: [], unplaced }));
    await screen.findByText('No one is on the map yet');
    await press('2 not on the map');
    const list = screen.getByRole('dialog', { name: 'Not on the map' });
    expect([...list.querySelectorAll('li .text')].map((row) => [...row.children].map((line) => line.textContent))).toEqual([
      ['Person 8', 'PO Box 3', 'This address names no town'],
      ['Sam Example', '14 Example Row, Nowhere', 'No town, or more than one, matches this address'],
    ]);
    expect(within(list).getByRole('button', { name: 'Set location for Sam Example' })).toBeTruthy();
  });

  const profile = (extra: Record<string, unknown> = {}) => ({
    addresses: [{
      person_id: 3, address_kind: 'postal', original_value: '1 Example Road, Suva', free_text: '1 Example Road, Suva',
      envelope: { id: 9, ordinal: 0, source: 'user', vcard: {} }, ...extra,
    }],
  });

  it('opens one fresh pin when Set location is pressed twice during the reload', async () => {
    let placedElsewhere = false;
    let reads = 0;
    setup({}, (request) => {
      if (request.url.includes('/profile')) {
        reads++;
        return Response.json(profile({ geo_uri: 'geo:38.8,-9.4' }));
      }
      return Response.json(placedElsewhere
        ? { people: [placed(7, 'Sam Example', -9.4, 38.8, { pin_source: 'saved_point' })], unplaced: [] }
        : { people, unplaced });
    });
    await fireEvent.click(await screen.findByRole('button', { name: '2 not on the map' }));
    placedElsewhere = true;
    const set = screen.getByRole('button', { name: 'Set location for Sam Example' });
    await Promise.all([fireEvent.click(set), fireEvent.click(set)]);
    await screen.findByRole('button', { name: 'Use address again' });
    expect(screen.getByText('38.8000, -9.4000')).toBeTruthy();
    expect(reads).toBe(1);
  });

  it('reloads after a location is set and shows the person', async () => {
    let saved = false;
    setup({}, (request) => {
      if (request.url.includes('/profile')) {
        saved ||= request.method === 'PATCH';
        return Response.json(profile(), { headers: { ETag: '"1"' } });
      }
      return Response.json(saved
        ? { people: [...people, placed(7, 'Sam Example', -9.4, 38.8, { pin_source: 'saved_point' })], unplaced: [] }
        : { people, unplaced: unplaced.slice(0, 1) });
    });
    await fireEvent.click(await screen.findByRole('button', { name: '1 not on the map' }));
    await press('Set location for Sam Example');
    await fireEvent.click(await screen.findByRole('button', { name: 'Drag the pin' }));
    await press('Save');

    await status('4 in view, of 4 on the map');
    await vi.waitFor(() => expect(canvas().textContent).toContain('show 7'));
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(screen.queryByRole('button', { name: /not on the map/ })).toBeNull();
  });

  it('moves focus to the count when the last pin is removed', async () => {
    let removed = false;
    setup({}, (request) => {
      if (request.url.includes('/profile')) {
        removed ||= request.method === 'PATCH';
        return Response.json(profile({ geo_uri: 'geo:-18.14,178.44' }), { headers: { ETag: '"1"' } });
      }
      return Response.json(removed
        ? { people: [], unplaced: [{ id: 3, display_name: 'Cy Example', address: '1 Example Road, Suva', reason: 'town_not_found' }] }
        : { people: [people[2]], unplaced: [] });
    });
    await status('1 in view, of 1 on the map');
    await press('Adjust pin from the map');
    await fireEvent.click(await screen.findByRole('button', { name: 'Use address again' }));

    const count = await screen.findByRole('button', { name: '1 not on the map' });
    await vi.waitFor(() => expect(document.activeElement).toBe(count));
  });
});
