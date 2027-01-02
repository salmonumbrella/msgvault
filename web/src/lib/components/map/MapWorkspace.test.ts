import { dismissFlash, getFlashes } from '@kenn-io/kit-ui';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import type { MapView } from '../../api/generated/models';
import { MapViews } from '../../map/views.svelte';
import MapWorkspace from './MapWorkspace.svelte';
import { fiji, lisbon as savedLisbon, placed } from './people.test-support';

vi.mock('./MapCanvas.svelte', () => import('./MapCanvas.test-support.svelte'));

const people = [
  placed(1, 'Ana Example', -9.14, 38.72, {
    address: 'Rua Example 1, Alfama, Lisboa', matched_place: 'Lisbon, Portugal', organizations: ['Harbour Labs']
  }),
  placed(2, 'Bo Sample', -9.14, 38.72, { matched_place: 'Lisbon, Portugal', days_overdue: 12 }),
  placed(3, '', 178.44, -18.14, { address: '1 Example Road, Suva', pin_source: 'saved_point' }),
];

const lisbon = { ...savedLisbon, query: 'harbour' };

type Props = { query?: string; chosen?: number[]; view?: number | null };
type SavedViews = { revision: number; views: MapView[] };

const accept = (saved: SavedViews) => Response.json({ ...saved, revision: saved.revision + 1 });
const conflict = () => Response.json({ error: 'map_views_changed' }, { status: 409 });

function setup(props: Props = {}, respond = () => Response.json({ people }),
  respondViews: () => Response | Promise<Response> = () => Response.json({ revision: 2, views: [lisbon, fiji] }),
  respondSave = accept) {
  const handlers = { onOpenPerson: vi.fn(), onShowEveryone: vi.fn(), beforeRead: vi.fn(), onViewChange: vi.fn(), onViewDeleted: vi.fn() };
  const client = createAPIClient(async (input) => {
    const request = input as Request;
    if (!new URL(request.url).pathname.endsWith('/map/views')) return respond();
    if (request.method !== 'PUT') return respondViews();
    const saved = await request.json();
    // Refused as the store refuses it.
    if (saved.views.some((view: { name: string }) => !view.name.trim())) {
      return Response.json({ error: 'invalid_map_views', message: 'Give the view a name.' }, { status: 400 });
    }
    return respondSave(saved);
  });
  const views = new MapViews(client);
  const view = render(MapWorkspace, { client, query: '', chosen: [], views, view: null, ...handlers, ...props });
  return { ...handlers, ...view, views };
}

/** The saved view's own button, which the header's button shares a name with once it is chosen. */
const row = async (name: string) => within(await screen.findByRole('dialog', { name: 'Saved views' })).findByRole('button', { name });

const status = (text: string) => screen.findByText(text, { selector: '[role="status"]' });
const canvas = () => screen.getByRole('region', { name: 'World map' });
const press = (name: string) => fireEvent.click(screen.getByRole('button', { name }));
const names = (list: HTMLElement) => [...list.querySelectorAll('.row__name')].map((name) => name.textContent);

describe('MapWorkspace', () => {
  beforeEach(() => {
    vi.stubGlobal('fetch', async () => Response.json({ type: 'FeatureCollection', features: [] }));
    for (const flash of getFlashes()) dismissFlash(flash.id);
  });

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

  it('moves the map to a chosen view and asks for its address and filter', async () => {
    const { onViewChange, views } = setup();
    await status('3 in view, of 3 on the map');

    await press('Views');
    await fireEvent.click(await row('Fiji'));
    expect(canvas().textContent).toContain('area 170,-20,190,-14');
    expect(canvas().textContent).not.toContain('at once');
    expect(onViewChange).toHaveBeenLastCalledWith({ mapView: 2, mapQuery: '' }, 'push');
    expect(views.last).toEqual(fiji);
    expect(screen.queryByRole('dialog', { name: 'Saved views' })).toBeNull();
  });

  it('opens the view in the address at once, over a link\'s people, with its filter as saved now', async () => {
    const { onViewChange } = setup({ view: 1, chosen: [1, 3] });
    await waitFor(() => expect(canvas().textContent).toContain('area -10,38,-9,39 at once'));
    expect(onViewChange).toHaveBeenLastCalledWith({ mapView: 1, mapQuery: 'harbour' }, 'replace');
    expect(screen.getByRole('button', { name: 'Lisbon' })).toBeTruthy();
    expect(screen.getByText('2 chosen people')).toBeTruthy();
  });

  it('drops a deleted view from the address and says so', async () => {
    const { onViewChange } = setup({ view: 9 });
    await waitFor(() => expect(getFlashes().map((flash) => flash.message)).toContain('That view was deleted.'));
    expect(onViewChange).toHaveBeenCalledWith({ mapView: null }, 'replace');
    expect(canvas().textContent).not.toContain('area');
  });

  it('keeps the address while the views cannot load, and opens it after Retry', async () => {
    let failing = true;
    const { onViewChange } = setup({ view: 2 }, undefined,
      () => (failing ? Response.json({ message: 'No archive' }, { status: 500 }) : Response.json({ revision: 2, views: [fiji] })));
    await status('3 in view, of 3 on the map');

    await press('Views');
    expect(await screen.findByText("Couldn't load your views.")).toBeTruthy();
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Save current view…' }).disabled).toBe(true);
    expect(onViewChange).not.toHaveBeenCalled();

    failing = false;
    await press('Retry');
    await waitFor(() => expect(canvas().textContent).toContain('area 170,-20,190,-14 at once'));
  });

  it('keeps the rows and offers Retry when the views cannot be refreshed', async () => {
    let failing = false;
    setup({}, undefined, () => (failing ? Response.json({ message: 'No archive' }, { status: 500 })
      : Response.json({ revision: 2, views: [lisbon, fiji] })), conflict);
    await status('3 in view, of 3 on the map');
    await press('Views');
    const button = await row('Lisbon');

    // A refused save reads the list again.
    failing = true;
    await fireEvent.keyDown(button, { key: 'ArrowDown', altKey: true });
    expect(await screen.findByText("Couldn't load your views.")).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy();
    expect(await row('Fiji')).toBeTruthy();

    failing = false;
    await press('Retry');
    await waitFor(() => expect(screen.queryByText("Couldn't load your views.")).toBeNull());
    expect(await row('Fiji')).toBeTruthy();
  });

  it('does not call a view deleted from a list that could not be refreshed', async () => {
    let failing = false;
    const { onViewChange, views, rerender } = setup({}, undefined,
      () => (failing ? Response.json({ message: 'No archive' }, { status: 500 }) : Response.json({ revision: 2, views: [fiji] })));
    await status('3 in view, of 3 on the map');
    await waitFor(() => expect(views.list).not.toBeNull());

    failing = true;
    await views.load();
    await rerender({ view: 9 });
    expect(onViewChange).not.toHaveBeenCalled();
  });

  it('moves a view with Alt+Down, keeps focus on it and says where it went', async () => {
    const { views } = setup();
    await status('3 in view, of 3 on the map');
    await press('Views');
    const button = await row('Lisbon');
    button.focus();

    await fireEvent.keyDown(button, { key: 'ArrowDown', altKey: true });
    expect(await screen.findByText('Lisbon, 2 of 2')).toBeTruthy();
    expect(views.list!.map((view) => view.name)).toEqual(['Fiji', 'Lisbon']);
    await waitFor(() => expect(document.activeElement).toBe(button));
  });

  it('refuses a move made in a panel that another browser has since reordered', async () => {
    let stored = { revision: 2, views: [lisbon, fiji] };
    let held = Promise.resolve();
    const save = vi.fn((sent: SavedViews) => {
      if (sent.revision !== stored.revision) return conflict();
      stored = { ...sent, revision: sent.revision + 1 };
      return Response.json(stored);
    });
    const { views } = setup({}, undefined, async () => { await held; return Response.json(stored); }, save);
    await status('3 in view, of 3 on the map');
    await waitFor(() => expect(views.list).not.toBeNull());
    stored = { revision: 3, views: [fiji, lisbon] };

    // A read started by opening the panel stays unanswered until after the keypress.
    let release!: () => void;
    held = new Promise((resolve) => (release = resolve));
    await press('Views');
    await fireEvent.keyDown(await row('Lisbon'), { key: 'ArrowDown', altKey: true });
    release();

    await waitFor(() => expect(save).toHaveBeenCalled());
    expect(stored.views.map((view) => view.name)).toEqual(['Fiji', 'Lisbon']);
    await waitFor(() => expect(getFlashes().map((flash) => flash.message))
      .toContain('Your views have changed. Open Views to check them, then try again.'));
    expect(views.list!.map((view) => view.name)).toEqual(['Fiji', 'Lisbon']);
  });

  it.each([
    ['Rename view', 'Lisbon actions', 'Rename', ''],
    ['Save current view', null, 'Save', '   '],
  ])('says why %s refuses the name and keeps it open', async (title, actions, submit, name) => {
    setup();
    await status('3 in view, of 3 on the map');
    await press('Views');
    await row('Lisbon');
    if (actions) {
      await press(actions);
      await fireEvent.click(await screen.findByRole('menuitem', { name: 'Rename…' }));
    } else await press('Save current view…');

    const dialog = await screen.findByRole('dialog', { name: title });
    const input = within(dialog).getByRole<HTMLInputElement>('textbox', { name: 'Name' });
    await fireEvent.input(input, { target: { value: name } });
    await fireEvent.click(within(dialog).getByRole('button', { name: submit }));
    expect((await within(dialog).findByRole('alert')).textContent).toBe('Give the view a name.');
    expect(input.value).toBe(name);
    expect(dialog.isConnected).toBe(true);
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
