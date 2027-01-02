import { dismissFlash, getFlashes } from '@kenn-io/kit-ui';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import type { MapView } from '../../api/generated/models';
import { ExploreState } from '../../explore/state.svelte';
import { fiji, lisbon as savedLisbon, placed } from '../map/people.test-support';
import AppShell from './AppShell.svelte';

vi.mock('../map/MapCanvas.svelte', () => import('../map/MapCanvas.test-support.svelte'));

const person = placed(7, 'Ana Example', -9.14, 38.72, { address: 'Lisbon', pin_source: 'saved_point' });
const lisbon = { ...savedLisbon, query: 'ana' };
let saved = { revision: 1, views: [lisbon] };
/** The kind of views request that answers 503. */
let failing: 'GET' | 'PUT' | null = null;
/** Keeps views requests waiting until it resolves. */
let held: Promise<void> | undefined;
/** Refuses a save as made from an old list. */
let conflicting = false;
const client = createAPIClient(async (input) => {
  const request = input as Request;
  const path = new URL(request.url).pathname;
  if (path === '/api/v1/map/people') return Response.json({ people: [person] });
  if (path === '/api/v1/map/views') {
    await held;
    if (request.method === failing) return new Response(null, { status: 503 });
    if (request.method === 'PUT') {
      if (conflicting) return Response.json({ error: 'map_views_changed' }, { status: 409 });
      const next = await request.json();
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
    held = undefined;
    conflicting = false;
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

  async function openLisbon(...more: MapView[]) {
    saved = { revision: 1, views: [lisbon, ...more] };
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

  const names = () => saved.views.map((view) => view.name);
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

  it('returns to the remembered camera after opening a person and going back', async () => {
    const { state, done } = await openLisbon();
    await fireEvent.click(within(map()).getByRole('button', { name: 'Look at open sea' }));
    await fireEvent.click(within(map()).getByRole('button', { name: 'Open from the map' }));
    expect(state.current.workspace).toBe('relationships');

    window.history.back();
    await waitFor(() => expect(map().dataset.camera).toBe('[-35,5,6]'));
    expect(state.current.mapView).toBe(1);
    // Nothing moves the map off the camera it reopened on.
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(map().querySelector('output')!.textContent).toBe('');
    done();
  });

  it('deletes the chosen view at once and puts it back with Undo', async () => {
    const { state, done } = await openLisbon();
    await fireEvent.click(screen.getByRole('button', { name: 'Lisbon' }));
    const panel = await screen.findByRole('dialog', { name: 'Saved views' });
    await fireEvent.click(await within(panel).findByRole('button', { name: 'Lisbon actions' }));
    await fireEvent.click(await screen.findByRole('menuitem', { name: 'Delete' }));

    const undo = await screen.findByRole('button', { name: 'Undo' });
    expect(screen.getByText('Deleted “Lisbon”')).toBeTruthy();
    expect(state.current).toMatchObject({ mapView: null, mapQuery: 'ana' });
    expect(saved.views).toEqual([]);
    expect(screen.queryByText('That view was deleted.')).toBeNull();
    await waitFor(() => expect(document.activeElement).toBe(undo));

    await fireEvent.click(undo);
    await waitFor(() => expect(saved.views).toEqual([lisbon]));
    await waitFor(() => expect(document.activeElement).toBe(within(panel).getByRole('button', { name: 'Lisbon' })));
    done();
  });

  it('keeps the address when the chosen view cannot be deleted', async () => {
    const { state, done } = await openLisbon();
    failing = 'PUT';
    await deleteView('Lisbon');
    expect(await screen.findByText(saveFailed)).toBeTruthy();
    expect(state.current.mapView).toBe(1);
    done();
  });

  it('offers Undo again when putting a view back fails', async () => {
    const { done } = await openLisbon();
    await deleteView('Lisbon');
    const undo = await screen.findByRole('button', { name: 'Undo' });
    failing = 'PUT';
    await fireEvent.click(undo);
    expect(await screen.findByText(saveFailed)).toBeTruthy();

    failing = null;
    await fireEvent.click(screen.getByRole('button', { name: 'Undo' }));
    await waitFor(() => expect(saved.views).toEqual([lisbon]));
    done();
  });

  it.each([['Lisbon', 'Porto'], ['Porto', 'Lisbon']])('puts %s and %s back in their order, deleted and undone in that order', async (first, second) => {
    const porto = { ...lisbon, id: 3, name: 'Porto' };
    const { done } = await openLisbon(porto, fiji);
    const all = ['Lisbon', 'Porto', 'Fiji'];
    await deleteView(first);
    await waitFor(() => expect(names()).toEqual(all.filter((name) => name !== first)));
    await deleteView(second);
    await waitFor(() => expect(screen.getAllByRole('button', { name: 'Undo' })).toHaveLength(2));

    await fireEvent.click(screen.getAllByRole('button', { name: 'Undo' })[0]!);
    await waitFor(() => expect(names()).toEqual(all.filter((name) => name !== second)));
    await fireEvent.click(screen.getByRole('button', { name: 'Undo' }));
    await waitFor(() => expect(names()).toEqual(all));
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

  it('leaves a view chosen while an update was being saved', async () => {
    const { state, done } = await openLisbon({ ...fiji, query: 'ana' });
    let release!: () => void;
    await openPanel();
    held = new Promise((resolve) => (release = resolve));
    await fireEvent.click(screen.getByRole('button', { name: 'Update “Lisbon” to this map' }));
    await fireEvent.click(await within(await openPanel()).findByRole('button', { name: 'Fiji' }));
    expect(state.current.mapView).toBe(2);

    release();
    await waitFor(() => expect(saved.revision).toBe(2));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(state.current.mapView).toBe(2);
    expect(within(await openPanel()).getByRole('button', { name: 'Update “Fiji” to this map' })).toBeTruthy();
    done();
  });
});
