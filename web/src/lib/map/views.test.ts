import { expect, it, vi } from 'vitest';
import { createAPIClient } from '../api/client';
import type { MapView } from '../api/generated/models';
import { MapViews } from './views.svelte';

const lisbon = { id: 1, name: 'Lisbon', west: -10, east: -9, south: 38, north: 39, query: 'friends' };
const fiji = { id: 2, name: 'Fiji', west: 170, east: 190, south: -20, north: -14, query: '' };
const changed = { ...lisbon, query: 'family' };
const list = (revision: number, ...views: MapView[]) => Response.json({ revision, views });
const conflict = () => Response.json({ error: 'map_views_changed' }, { status: 409 });

async function setup(...responses: Response[]) {
  const fetch = vi.fn<typeof globalThis.fetch>().mockResolvedValueOnce(list(2, lisbon, fiji));
  for (const response of responses) fetch.mockResolvedValueOnce(response);
  const views = new MapViews(createAPIClient(fetch));
  await views.load();
  const writes = () => Promise.all(fetch.mock.calls.flatMap(([input]) => {
    const request = input as Request;
    return request.method === 'PUT' ? [request.json()] : [];
  }));
  return { views, writes };
}

it('reapplies a rename to the latest list without losing another edit', async () => {
  const renamed = { ...fiji, name: 'Islands' };
  const { views, writes } = await setup(conflict(), list(3, changed, fiji), list(4, changed, renamed));
  expect(await views.rename(fiji, renamed.name)).toBeNull();
  expect(await writes()).toEqual([
    { revision: 2, views: [lisbon, renamed] },
    { revision: 3, views: [changed, renamed] }
  ]);
  expect(views.list).toEqual([changed, renamed]);
});

it('refuses a rename or delete when the view changed', async () => {
  const { views, writes } = await setup(conflict(), list(3, changed, fiji));
  expect(await views.rename(lisbon, 'City')).toContain('Check your views, then try again.');
  expect(await views.remove(lisbon)).toContain('changed or deleted in another browser');
  expect(await writes()).toHaveLength(1);
});

it('shows the new order without retrying a move', async () => {
  const { views, writes } = await setup(conflict(), list(3, fiji, lisbon));
  expect(await views.move(fiji, 0)).toContain('The order changed');
  expect(await writes()).toEqual([{ revision: 2, views: [fiji, lisbon] }]);
  expect(views.list).toEqual([fiji, lisbon]);
});

it('stops after one retry and shows the latest list if both writes conflict', async () => {
  const { views, writes } = await setup(conflict(), list(3, changed, fiji), conflict(), list(4, changed));
  expect(await views.rename(fiji, 'Islands')).toContain('changed in another browser');
  expect(await writes()).toHaveLength(2);
  expect(views.list).toEqual([changed]);
});

it('keeps the chosen copy through reload and rename so a stale update is refused', async () => {
  const renamed = { ...changed, name: 'City' };
  const { views, writes } = await setup(list(3, changed, fiji), list(4, renamed, fiji));
  views.choose(lisbon);
  await views.load();
  expect(views.last).toEqual(lisbon);
  expect(await views.rename(changed, ' City ')).toBeNull();
  expect(views.last).toEqual({ ...lisbon, name: 'City' });
  expect(await views.update(views.last!, fiji)).toContain('choose it to see the new version');
  expect(await writes()).toHaveLength(1);
});

it('serializes delete and Undo with the same ID and position', async () => {
  const { views, writes } = await setup(list(3, fiji), list(4, lisbon, fiji));
  views.choose(lisbon);
  expect(await Promise.all([views.remove(lisbon), views.restore(lisbon, 0)])).toEqual([null, null]);
  expect(await writes()).toEqual([{ revision: 2, views: [fiji] }, { revision: 3, views: [lisbon, fiji] }]);
  expect(views.last).toBeNull();
});

it('remembers the server-assigned ID and normalized filter on save and update', async () => {
  const saved = { ...lisbon, id: 3, name: 'City' };
  const updated = { ...saved, query: 'family' };
  const { views, writes } = await setup(list(3, lisbon, fiji, saved), list(4, lisbon, fiji, updated));
  expect(await views.save('City', lisbon)).toBeNull();
  expect(views.last).toEqual(saved);
  expect(await views.update(saved, { ...saved, query: ' family ' })).toBeNull();
  expect(views.last).toEqual(updated);
  expect(await writes()).toEqual([
    { revision: 2, views: [lisbon, fiji, { ...saved, id: 0 }] },
    { revision: 3, views: [lisbon, fiji, { ...updated, query: ' family ' }] }
  ]);
});

it('reports validation and network failures and recovers on Retry', async () => {
  const message = 'A name can have at most 60 characters.';
  const unavailable = () => new Response(null, { status: 503 });
  const { views } = await setup(Response.json({ error: 'invalid_map_views', message }, { status: 400 }),
    unavailable(), unavailable(), list(3, changed));
  expect(await views.rename(lisbon, 'x'.repeat(61))).toBe(message);
  expect(await views.remove(fiji)).toBe("Couldn't save your views. Try again.");
  await views.load();
  expect(views.failed).toBe(true);
  expect(views.list).toBeNull();
  await views.load();
  expect(views.failed).toBe(false);
  expect(views.list).toEqual([changed]);
});
