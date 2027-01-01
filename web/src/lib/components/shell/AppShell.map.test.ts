import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { describe, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import { ExploreState } from '../../explore/state.svelte';
import { placed } from '../map/people.test-support';
import AppShell from './AppShell.svelte';

vi.mock('../map/MapCanvas.svelte', () => import('../map/MapCanvas.test-support.svelte'));

const person = placed(7, 'Ana Example', -9.14, 38.72, { address: 'Lisbon', pin_source: 'saved_point' });
const lisbon = { id: 1, name: 'Lisbon', west: -10, south: 38, east: -9, north: 39, query: 'ana' };
let saved = { revision: 1, views: [lisbon] };
const client = createAPIClient(async (input) => {
  const request = input as Request;
  const path = new URL(request.url).pathname;
  if (path === '/api/v1/map/people') return Response.json({ people: [person] });
  if (path === '/api/v1/map/views') {
    if (request.method === 'PUT') {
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

  async function openLisbon() {
    saved = { revision: 1, views: [lisbon] };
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
    await waitFor(() => expect(document.activeElement).toBe(undo));

    await fireEvent.click(undo);
    await waitFor(() => expect(saved.views).toEqual([lisbon]));
    await waitFor(() => expect(document.activeElement).toBe(within(panel).getByRole('button', { name: 'Lisbon' })));
    done();
  });
});
