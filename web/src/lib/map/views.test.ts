import { expect, it, vi } from 'vitest';
import { createAPIClient } from '../api/client';
import type { MapView } from '../api/generated/models';
import { fiji, lisbon } from '../components/map/people.test-support';
import { MapViews } from './views.svelte';

const changed = { ...lisbon, query: 'family' };
const porto = { ...lisbon, id: 3, name: 'Porto' };
const stale = 'Your views have changed. Open Views to check them, then try again.';
const list = (revision: number, ...views: MapView[]) => Response.json({ revision, views });
const conflict = () => Response.json({ error: 'map_views_changed' }, { status: 409 });

async function setup(...responses: Response[]) {
  const fetch = vi.fn<typeof globalThis.fetch>().mockResolvedValueOnce(list(2, lisbon, fiji));
  for (const response of responses) fetch.mockResolvedValueOnce(response);
  const views = new MapViews(createAPIClient(fetch));
  await views.load();
  const writes = () => Promise.all(fetch.mock.calls.flatMap(([input]) => {
    const request = input as Request;
    return request.method === 'PUT' ? [request.clone().json()] : [];
  }));
  return { views, writes };
}

it('writes once on a conflict, shows the new list, and saves on the second try', async () => {
  const renamed = { ...fiji, name: 'Islands' };
  const { views, writes } = await setup(conflict(), list(3, changed, fiji), list(4, changed, renamed));
  expect(await views.rename(fiji, renamed.name)).toBe(stale);
  expect(views.list).toEqual([changed, fiji]);
  expect(await writes()).toHaveLength(1);

  expect(await views.rename(fiji, renamed.name)).toBeNull();
  expect(await writes()).toEqual([
    { revision: 2, views: [lisbon, renamed] },
    { revision: 3, views: [changed, renamed] }
  ]);
});

it('still refuses a view changed elsewhere on the second try', async () => {
  const { views, writes } = await setup(conflict(), list(3, changed, fiji));
  expect(await views.rename(lisbon, 'City')).toBe(stale);
  expect(await views.rename(lisbon, 'City')).toBe(stale);
  expect(await views.remove(lisbon)).toBe(stale);
  expect(await writes()).toHaveLength(1);
});

it('moves a view while its own delete is still being saved', async () => {
  const { views, writes } = await setup(list(3, lisbon, fiji, porto), list(4, fiji, porto), list(5, porto, fiji));
  await views.save('Porto', porto);
  expect(await Promise.all([views.remove(lisbon), views.move(porto, fiji)])).toEqual([null, null]);
  expect((await writes()).at(-1)).toEqual({ revision: 4, views: [porto, fiji] });
  expect(await views.move(lisbon, fiji)).toBe(stale);
  expect(await writes()).toHaveLength(3);
});

it('puts a view back ahead of the one that followed it, wherever a move took that', async () => {
  const { views } = await setup(list(3, lisbon, fiji, porto), list(4, fiji, porto), list(5, porto, fiji),
    list(6, porto, lisbon, fiji));
  await views.save('Porto', porto);
  await views.remove(lisbon);
  await views.move(porto, fiji);
  expect(await views.restore(lisbon)).toBeNull();
  expect(views.list).toEqual([porto, lisbon, fiji]);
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

it('serializes delete and Undo with the same ID and position, keeping the chosen view', async () => {
  const { views, writes } = await setup(list(3, fiji), list(4, lisbon, fiji));
  views.choose(lisbon);
  expect(await Promise.all([views.remove(lisbon), views.restore(lisbon)])).toEqual([null, null]);
  expect(await writes()).toEqual([{ revision: 2, views: [fiji] }, { revision: 3, views: [lisbon, fiji] }]);
  expect(views.last).toEqual(lisbon);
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
  expect(views.list).toEqual([lisbon, fiji]);
  await views.load();
  expect(views.failed).toBe(false);
  expect(views.list).toEqual([changed]);
});
