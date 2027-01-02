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

it('writes once on a conflict, shows the new list, and then saves only a view that is unchanged', async () => {
  const renamed = { ...fiji, name: 'Islands' };
  const { views, writes } = await setup(conflict(), list(3, changed, fiji), list(4, changed, renamed));
  expect(await views.rename(fiji, renamed.name)).toBe(stale);
  expect(views.list).toEqual([changed, fiji]);
  expect(await views.rename(lisbon, 'City')).toBe(stale);
  expect(await views.remove(lisbon)).toBe(stale);
  expect(await writes()).toHaveLength(1);

  expect(await views.rename(fiji, renamed.name)).toBeNull();
  expect(await writes()).toEqual([
    { revision: 2, views: [lisbon, renamed] },
    { revision: 3, views: [changed, renamed] }
  ]);
});

it('moves a view while another\'s delete is being saved, then puts that one back ahead of its follower', async () => {
  const { views, writes } = await setup(list(3, lisbon, fiji, porto), list(4, fiji, porto), list(5, porto, fiji),
    list(6, porto, lisbon, fiji));
  await views.save('Porto', porto);
  expect(await Promise.all([views.remove(lisbon), views.move(porto, fiji)])).toEqual([null, null]);
  expect((await writes()).at(-1)).toEqual({ revision: 4, views: [porto, fiji] });
  expect(await views.move(lisbon, fiji)).toBe(stale);
  expect(await writes()).toHaveLength(3);

  expect(await views.restore(lisbon)).toBeNull();
  expect((await writes()).at(-1)).toEqual({ revision: 5, views: [porto, lisbon, fiji] });
});

it.each([
  ['Lisbon', lisbon, porto],
  ['Porto', porto, lisbon]
])('puts two neighbours back in their places, deleted and undone %s first', async (_, first, second) => {
  const all = [lisbon, porto, fiji];
  const without = all.filter((view) => view !== first);
  const { views, writes } = await setup(list(3, ...all), list(4, ...without), list(5, fiji),
    list(6, first, fiji), list(7, ...all));
  await views.load();
  expect(await views.remove(first)).toBeNull();
  expect(await views.remove(second)).toBeNull();
  expect(await views.restore(first)).toBeNull();
  expect(await views.restore(second)).toBeNull();
  expect((await writes()).map((write) => write.views)).toEqual([without, [fiji], [first, fiji], all]);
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
  const again = { ...updated, query: 'friends' };
  const { views, writes } = await setup(list(3, lisbon, fiji, saved), list(4, lisbon, fiji, updated),
    list(5, lisbon, fiji, again));
  expect(await views.save('City', lisbon)).toBeNull();
  expect(views.last).toEqual(saved);
  expect(await views.update(saved, { ...saved, query: ' family ' })).toBeNull();
  expect(views.last).toEqual(updated);
  expect(await writes()).toEqual([
    { revision: 2, views: [lisbon, fiji, { ...saved, id: 0 }] },
    { revision: 3, views: [lisbon, fiji, { ...updated, query: ' family ' }] }
  ]);

  // Another view chosen while an update is being saved stays chosen.
  const updating = views.update(updated, again);
  views.choose(fiji);
  expect(await updating).toBeNull();
  expect(views.last).toEqual(fiji);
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
