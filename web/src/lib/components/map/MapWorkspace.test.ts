import { MEDIA } from '@kenn-io/kit-ui';
import { fireEvent, render, screen, within } from '@testing-library/svelte';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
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

function setup(props: { query?: string; chosen?: number[] } = {}, respond = () => Response.json({ people })) {
  const handlers = { onOpenPerson: vi.fn(), onShowEveryone: vi.fn() };
  const client = createAPIClient(async () => respond());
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
