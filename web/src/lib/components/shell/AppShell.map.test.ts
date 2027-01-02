import { dismissFlash, getFlashes } from '@kenn-io/kit-ui';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import { ExploreState } from '../../explore/state.svelte';
import { fiji, lisbon as savedLisbon, placed } from '../map/people.test-support';
import AppShell from './AppShell.svelte';

vi.mock('../map/MapCanvas.svelte', () => import('../map/MapCanvas.test-support.svelte'));

const person = placed(7, 'Ana Example', -9.14, 38.72, { address: 'Lisbon', pin_source: 'saved_point' });
const lisbon = { ...savedLisbon, query: 'ana' };
let saved = { revision: 1, views: [lisbon] };
/** The kind of views request that answers 503. */
let failing: 'GET' | 'PUT' | null = null;
/** Refuses a save as made from an old list. */
let conflicting = false;
/** Keeps a save waiting for its answer. */
let holding: Promise<void> | null = null;
const client = createAPIClient(async (input) => {
  const request = input as Request;
  const path = new URL(request.url).pathname;
  if (path === '/api/v1/map/people') return Response.json({ people: [person] });
  if (path === '/api/v1/map/views') {
    if (request.method === failing) return new Response(null, { status: 503 });
    if (request.method === 'PUT') {
      if (conflicting) return Response.json({ error: 'map_views_changed' }, { status: 409 });
      const next = await request.json();
      await holding;
      saved = { ...next, revision: next.revision + 1 };
    }
    return Response.json(saved);
  }
  if (path === '/api/v1/sources/status') return Response.json({ sources: [] });
  if (path === '/api/v1/operations/status') return Response.json({ lanes: [] });
  // Opening a person leaves Map for pages these fixtures don't fill.
  if (/^\/api\/v1\/(people|persons|directory|relationships|participants)\b/.test(path)) return new Response(null, { status: 404 });
  return Response.json({ rows: [], total_count: 0, cache_revision: 'cache-1', search_provenance: {} });
});

describe('AppShell on Map', () => {
  afterEach(() => {
    failing = null;
    conflicting = false;
    holding = null;
    vi.useRealTimers();
    for (const flash of getFlashes()) dismissFlash(flash.id);
  });

  it('filters in place and gives F and I to the map, leaving F to filters elsewhere', async () => {
    vi.stubGlobal('fetch', async () => Response.json({ type: 'FeatureCollection', features: [] }));
    window.history.replaceState(null, '', '/?workspace=map');
    const state = new ExploreState(window);
    const rendered = render(AppShell, { client, state, enabled: false });
    const map = await screen.findByRole('region', { name: 'World map' });

    await fireEvent.keyDown(window, { key: 'f' });
    expect(map.textContent).toContain('fit 7');
    await fireEvent.keyDown(window, { key: 'i' });
    const list = await screen.findByRole('complementary', { name: 'People in view' });
    expect(within(list).getByText('Ana Example')).toBeTruthy();
    await fireEvent.keyDown(window, { key: 'i' });
    expect(screen.queryByRole('complementary', { name: 'People in view' })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'People in view' }));

    const commands = async () => {
      await fireEvent.keyDown(window, { key: 'k', ctrlKey: true });
      const palette = await screen.findByRole('dialog', { name: 'Messages commands' });
      const names = within(palette).getAllByRole('option')
        .filter((option) => option.getAttribute('aria-disabled') !== 'true')
        .map((option) => option.textContent ?? '');
      await fireEvent.keyDown(within(palette).getByRole('combobox'), { key: 'Escape' });
      await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Messages commands' })).toBeNull());
      return ['Open filters', 'Fit everyone on the Map', 'Show or hide People in view on the Map']
        .filter((label) => names.some((name) => name.includes(label)));
    };
    expect(await commands()).toEqual(['Fit everyone on the Map', 'Show or hide People in view on the Map']);

    const filter = screen.getByRole('searchbox', { name: 'Filter people' });
    await fireEvent.input(filter, { target: { value: 'ana' } });
    await waitFor(() => expect(state.current.mapQuery).toBe('ana'));
    await fireEvent.submit(filter.closest('form')!);
    await waitFor(() => expect(state.current.mapQuery).toBe('ana'));
    expect(state.current.workspace).toBe('map');

    await fireEvent.click(screen.getByRole('button', { name: 'Messages' }));
    await fireEvent.keyDown(window, { key: 'f' });
    expect(screen.getByRole('button', { name: 'Filter' }).getAttribute('aria-expanded')).toBe('true');
    expect(await commands()).toEqual(['Open filters']);
    rendered.unmount();
    state.destroy();
  });

  async function openLisbon(views = [lisbon]) {
    saved = { revision: 1, views };
    vi.stubGlobal('fetch', async () => Response.json({ type: 'FeatureCollection', features: [] }));
    window.history.replaceState(null, '', '/?workspace=map');
    const state = new ExploreState(window);
    const rendered = render(AppShell, { client, state, enabled: false });
    await screen.findByRole('region', { name: 'World map' });
    await fireEvent.click(screen.getByRole('button', { name: 'Views' }));
    const panel = await screen.findByRole('dialog', { name: 'Saved views' });
    await fireEvent.click(await within(panel).findByRole('button', { name: 'Lisbon' }));
    expect(state.current).toMatchObject({ mapView: 1, mapQuery: 'ana' });
    return { state, done: () => { rendered.unmount(); state.destroy(); } };
  }

  async function openPanel() {
    if (!screen.queryByRole('dialog', { name: 'Saved views' })) await fireEvent.click(document.querySelector('.map-views-button')!);
    return screen.findByRole('dialog', { name: 'Saved views' });
  }

  async function deleteView(name: string) {
    await fireEvent.click(await within(await openPanel()).findByRole('button', { name: `${name} actions` }));
    await fireEvent.click(await screen.findByRole('menuitem', { name: 'Delete' }));
  }

  const saveFailed = "Couldn't save your views. Try again.";

  const map = () => screen.getByRole('region', { name: 'World map' });
  const filter = () => screen.getByRole('searchbox', { name: 'Filter people' });

  it('keeps the view until the filter words change, and puts its words in the box', async () => {
    const { state, done } = await openLisbon();
    await waitFor(() => expect((filter() as HTMLInputElement).value).toBe('ana'));

    await fireEvent.submit(filter().closest('form')!);
    expect(state.current.mapView).toBe(1);
    await fireEvent.input(filter(), { target: { value: 'anab' } });
    await waitFor(() => expect(state.current).toMatchObject({ mapView: null, mapQuery: 'anab' }));
    expect(screen.getByRole('button', { name: 'Views' })).toBeTruthy();
    done();
  });

  it.each([
    ['the view is chosen again', lisbon],
    ['another view with the same filter is chosen', { ...fiji, query: 'ana' }],
  ])('keeps the view and its filter when %s over words still being typed', async (_, next) => {
    const { state, done } = await openLisbon(next.id === lisbon.id ? [lisbon] : [lisbon, next]);
    const row = await within(await openPanel()).findByRole('button', { name: next.name });
    vi.useFakeTimers();
    await fireEvent.input(filter(), { target: { value: 'zed' } });
    await fireEvent.click(row);
    // Past the typing delay, the words typed before choosing don't take the view back.
    await vi.advanceTimersByTimeAsync(300);
    expect(state.current).toMatchObject({ mapView: next.id, mapQuery: 'ana' });
    expect((filter() as HTMLInputElement).value).toBe('ana');
    done();
  });

  it('leaves the view when the filter changes while it is being updated', async () => {
    const { state, done } = await openLisbon();
    let answer = () => {};
    holding = new Promise<void>((resolve) => { answer = resolve; });
    await openPanel();
    await fireEvent.click(screen.getByRole('button', { name: 'Update “Lisbon” to this map' }));
    await fireEvent.input(filter(), { target: { value: 'zed' } });
    answer();
    await waitFor(() => expect(state.current.mapQuery).toBe('zed'));
    expect(state.current.mapView).toBeNull();
    expect(saved.views).toEqual([{ ...lisbon, west: -10, south: 35, east: -8, north: 42 }]);
    done();
  });

  it('returns to the remembered camera after opening a person and going back', async () => {
    const { state, done } = await openLisbon();
    await fireEvent.click(within(map()).getByRole('button', { name: 'Look at open sea' }));
    await fireEvent.click(within(map()).getByRole('button', { name: 'Open from the map' }));
    expect(state.current.workspace).toBe('relationships');

    window.history.back();
    await waitFor(() => expect(map().dataset.camera).toBe('[-35,5,6]'));
    expect(state.current.mapView).toBe(1);
    // Nothing moves the map off the camera it reopened on.
    expect(map().querySelector('output')!.textContent).toBe('');
    done();
  });

  it('deletes the chosen view at once and puts it back with Undo, and keeps it through failed saves', async () => {
    const { state, done } = await openLisbon();
    failing = 'PUT';
    await deleteView('Lisbon');
    expect(await screen.findByText(saveFailed)).toBeTruthy();
    expect(state.current.mapView).toBe(1);

    failing = null;
    const panel = await openPanel();
    await deleteView('Lisbon');
    const undo = await screen.findByRole('button', { name: 'Undo' });
    expect(screen.getByText('Deleted “Lisbon”')).toBeTruthy();
    expect(state.current).toMatchObject({ mapView: null, mapQuery: 'ana' });
    expect(saved.views).toEqual([]);
    expect(screen.queryByText('That view was deleted.')).toBeNull();
    await waitFor(() => expect(document.activeElement).toBe(undo));

    failing = 'PUT';
    await fireEvent.click(undo);
    // The delete's refusal is still up beside Undo's.
    await waitFor(() => expect(screen.getAllByText(saveFailed)).toHaveLength(2));

    failing = null;
    await fireEvent.click(screen.getByRole('button', { name: 'Undo' }));
    await waitFor(() => expect(saved.views).toEqual([lisbon]));
    await waitFor(() => expect(document.activeElement).toBe(within(panel).getByRole('button', { name: 'Lisbon' })));
    done();
  });

  it('still puts a deleted view back after the list cannot be refreshed', async () => {
    const { done } = await openLisbon();
    await deleteView('Lisbon');
    const undo = await screen.findByRole('button', { name: 'Undo' });
    // A refused save reads the list again.
    conflicting = true;
    failing = 'GET';
    await fireEvent.click(undo);
    await openPanel();
    expect(await screen.findByText("Couldn't load your views.")).toBeTruthy();

    conflicting = false;
    failing = null;
    // Offered again once the refused save returns.
    await fireEvent.click(await screen.findByRole('button', { name: 'Undo' }));
    await waitFor(() => expect(saved.views).toEqual([lisbon]));
    done();
  });

  it('updates the chosen view to what the map shows', async () => {
    const { done } = await openLisbon();
    await openPanel();
    await fireEvent.click(screen.getByRole('button', { name: 'Update “Lisbon” to this map' }));
    await waitFor(() => expect(saved.views).toEqual([{ ...lisbon, west: -10, south: 35, east: -8, north: 42 }]));
    done();
  });
});
