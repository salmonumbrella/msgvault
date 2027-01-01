import { expect, it } from 'vitest';
import { createAPIClient } from '../api/client';
import { cadenceInterval } from '../directory/labels';
import { loadContactList } from './contact-list';

async function picker(days: number | null, undoStatus = 200) {
  const writes: unknown[] = [];
  const client = createAPIClient(async input => {
    const request = input as Request;
    const { pathname, searchParams } = new URL(request.url);
    if (pathname.endsWith('/directory')) {
      expect(searchParams.get('limit')).toBe('1');
      return Response.json({ people: [], cadence_presets: [{ list: 'B', days: 60 }] });
    }
    if (pathname.endsWith('/attributes')) {
      expect(searchParams.get('universal_id')).toBe('34b52841-dcf5-40c6-a24e-628b049e85b2');
      const current = days === null ? [] : [{ id: 41, value: { type: 'integer', integer: days } }];
      return Response.json({ attributes: [{ definition: { slug: 'contact_frequency' }, current }] });
    }
    expect(pathname).toBe('/api/v1/people/7/attributes/contact_frequency');
    writes.push([request.method, request.method === 'PUT' ? await request.json() : Object.fromEntries(searchParams)]);
    if (writes.length > 1 && undoStatus !== 200) return Response.json({}, { status: undoStatus });
    return Response.json(request.method === 'PUT' ? { value: { id: 42 } } : { superseded: { id: 41 } });
  });
  const list = await loadContactList(client, 7, 'Ada Rivers', new AbortController().signal);
  return { ...list, writes };
}

it('offers the Directory presets and skips an unchanged list without Undo', async () => {
  const list = await picker(60);
  expect(list.presets).toEqual([{ list: 'B', days: 60 }]);
  expect(cadenceInterval(list.presets[0].days)).toBe('Every 2 months');
  expect(await list.change(60)).toBeUndefined();
  expect(list.writes).toEqual([]);
});

const put = (integer: number, expected_value_id: number) => ['PUT', { expected_value_id, value: { type: 'integer', integer } }];
const clear = (id: number) => ['DELETE', { expected_value_id: String(id) }];

it.each([
  { before: 45, after: 60, expected: [put(60, 41), put(45, 42)] },
  { before: 45, after: null, expected: [clear(41), put(45, 0)] },
  { before: null, after: 60, expected: [put(60, 0), clear(42)] },
])('undoes $before → $after only against the written value', async ({ before, after, expected }) => {
  const { change, writes } = await picker(before);
  const undo = await change(after);
  await undo!();
  expect(writes).toEqual(expected);
});

it.each([409, 404])('does not retry Undo after a %i', async status => {
  const { change, writes } = await picker(null, status);
  const undo = await change(60);
  await expect(undo!()).rejects.toThrow("Ada Rivers's contact list changed since, so nothing was undone.");
  expect(writes).toEqual([put(60, 0), clear(42)]);
});
