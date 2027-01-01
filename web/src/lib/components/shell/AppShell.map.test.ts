import { MEDIA } from '@kenn-io/kit-ui';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { describe, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import { ExploreState } from '../../explore/state.svelte';
import { placed } from '../map/people.test-support';
import AppShell from './AppShell.svelte';

vi.mock('../map/MapCanvas.svelte', () => import('../map/MapCanvas.test-support.svelte'));

const person = placed(7, 'Ana Example', -9.14, 38.72, { address: 'Lisbon', pin_source: 'saved_point' });
const client = createAPIClient(async (input) => {
  const path = new URL((input as Request).url).pathname;
  if (path === '/api/v1/map/people') return Response.json({ people: [person] });
  if (path === '/api/v1/sources/status') return Response.json({ sources: [] });
  if (path === '/api/v1/operations/status') return Response.json({ lanes: [] });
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
      return [
        'Open filters', 'Fit everyone on the Map', 'Show or hide People in view on the Map',
        'Select people on the Map by drawing round them',
      ]
        .filter((label) => names.some((name) => name.includes(label)));
    };
    expect(await commands()).toEqual([
      'Fit everyone on the Map', 'Show or hide People in view on the Map', 'Select people on the Map by drawing round them',
    ]);
    // A browser that cannot draw the map has nothing to draw a lasso on.
    await fireEvent.click(screen.getByRole('button', { name: 'Lose WebGL' }));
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

  it('turns the lasso on with L, leaves it then clears the selection with Esc, and documents it', async () => {
    vi.stubGlobal('fetch', async () => Response.json({ type: 'FeatureCollection', features: [] }));
    window.history.replaceState(null, '', '/?workspace=map');
    const state = new ExploreState(window);
    const rendered = render(AppShell, { client, state, enabled: false });
    let map = await screen.findByRole('region', { name: 'World map' });

    await fireEvent.keyDown(window, { key: 'l' });
    expect(map.dataset.lasso).toBe('true');
    await fireEvent.click(screen.getByRole('button', { name: 'Select' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: 'All in view' }));
    await fireEvent.keyDown(window, { key: 'Escape' });
    expect(map.dataset.lasso).toBe('false');
    expect(map.dataset.selected).toBe('7');

    // The selection is still there after another page, but the lasso is not.
    await fireEvent.keyDown(window, { key: 'l' });
    await fireEvent.click(screen.getByRole('button', { name: 'Messages' }));
    await fireEvent.click(screen.getByRole('button', { name: 'Map' }));
    map = await screen.findByRole('region', { name: 'World map' });
    await waitFor(() => expect(map.dataset.selected).toBe('7'));
    expect(map.dataset.lasso).toBe('false');
    await fireEvent.keyDown(window, { key: 'Escape' });
    expect(map.dataset.selected).toBe('');

    const label = 'Select people on the Map by drawing round them';
    await fireEvent.keyDown(window, { key: 'k', ctrlKey: true });
    const palette = await screen.findByRole('dialog', { name: 'Messages commands' });
    await fireEvent.click(within(palette).getByRole('option', { name: new RegExp(label) }));
    await waitFor(() => expect(map.dataset.lasso).toBe('true'));
    await fireEvent.keyDown(window, { key: '?', shiftKey: true });
    const help = await screen.findByRole('dialog', { name: 'Keyboard shortcuts' });
    expect(within(help).getByText(label)).toBeTruthy();
    rendered.unmount();
    state.destroy();
  });

  it('leaves the lasso out of Keyboard Help on a touch screen', async () => {
    const original = window.matchMedia;
    vi.spyOn(window, 'matchMedia').mockImplementation((query) => ({ ...original(query), matches: query === MEDIA.touch }));
    vi.stubGlobal('fetch', async () => Response.json({ type: 'FeatureCollection', features: [] }));
    window.history.replaceState(null, '', '/?workspace=map');
    const state = new ExploreState(window);
    const rendered = render(AppShell, { client, state, enabled: false });
    await screen.findByRole('region', { name: 'World map' });

    await fireEvent.keyDown(window, { key: '?', shiftKey: true });
    const help = await screen.findByRole('dialog', { name: 'Keyboard shortcuts' });
    expect(within(help).getByText('Show or hide People in view on the Map')).toBeTruthy();
    expect(within(help).queryByText('Select people on the Map by drawing round them')).toBeNull();
    rendered.unmount();
    state.destroy();
  });
});
