import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { describe, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import { directoryPerson } from '../../directory/entity-data.test-support';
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

  it('shows the people Ask listed, past an old filter, and returns to the button with Back', async () => {
    vi.stubGlobal('fetch', async () => Response.json({ type: 'FeatureCollection', features: [] }));
    const asking = createAPIClient(async (input) => {
      const path = new URL((input as Request).url).pathname;
      if (path === '/api/v1/people/ask') {
        return Response.json({ question: 'Lisbon', total: 1, results: [{ person: directoryPerson(7), approximate: false }] });
      }
      if (path === '/api/v1/map/people') return Response.json({ people: [person, placed(8, 'Bo Sample', -8.61, 41.15)] });
      return Response.json({ sources: [], lanes: [], rows: [], total_count: 0, cache_revision: 'cache-1', search_provenance: {} });
    });
    window.history.replaceState(null, '', '/?workspace=map');
    const state = new ExploreState(window);
    state.commitNavigation({ mapQuery: 'nobody' });
    state.commitNavigation({ workspace: 'ask', askQuestion: 'Lisbon' });
    const rendered = render(AppShell, { client: asking, state, enabled: false });

    await fireEvent.click(await screen.findByRole('button', { name: 'Show on map' }));
    const map = await screen.findByRole('region', { name: 'World map' });
    expect(screen.getByText('1 chosen person')).toBeTruthy();
    await fireEvent.keyDown(window, { key: 'f' });
    expect(within(map).getByRole('status').textContent).toBe('fit 7');

    window.history.back();
    await screen.findByRole('main', { name: 'Ask' });
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Show on map' })));
    rendered.unmount();
    state.destroy();
  });
});
