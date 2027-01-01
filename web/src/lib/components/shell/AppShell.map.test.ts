import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { describe, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import { ExploreState } from '../../explore/state.svelte';
import AppShell from './AppShell.svelte';

vi.mock('../map/MapCanvas.svelte', () => import('../map/MapCanvas.test-support.svelte'));

const person = {
  id: 7, display_name: 'Ana Example', longitude: -9.14, latitude: 38.72, address: 'Lisbon',
  organizations: [], pin_source: 'saved_point'
};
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

    const filter = screen.getByRole('searchbox', { name: 'Filter people' });
    await fireEvent.input(filter, { target: { value: 'ana' } });
    await fireEvent.submit(filter.closest('form')!);
    await waitFor(() => expect(state.current.mapQuery).toBe('ana'));
    expect(state.current.workspace).toBe('map');

    await fireEvent.click(screen.getByRole('button', { name: 'Messages' }));
    await fireEvent.keyDown(window, { key: 'f' });
    expect(screen.getByRole('button', { name: 'Filter' }).getAttribute('aria-expanded')).toBe('true');
    rendered.unmount();
    state.destroy();
  });
});
