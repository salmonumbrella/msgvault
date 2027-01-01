import { expect, it } from 'vitest';
import { createAPIClient } from '../api/client';
import { frequencyLabel } from '../directory/labels';
import { CONTACT_LISTS, writeContactLists } from './keep-in-touch';

it('labels preset and custom intervals without a due date', () => {
  expect(frequencyLabel({ list: 'B', frequency_days: 60 })).toBe('List B');
  expect(frequencyLabel({ frequency_days: 45 })).toBe('Every 45 days');
});

/** Holds each person's days and refuses what the server refuses. */
function server(days: Map<number, number>) {
  const ids = new Map<number, number>([...days.keys()].map(id => [id, id]));
  let next = 100;
  const requests: Request[] = [];
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    requests.push(request.clone());
    const url = new URL(request.url);
    const person = Number(url.pathname.split('/')[4]);
    const body = request.method === 'PUT' ? await request.json() as { value: { integer: number }; expected_value_id?: number } : undefined;
    const expected = body ? body.expected_value_id : url.searchParams.get('expected_value_id');
    const current = ids.get(person);
    if (!body && current === undefined) {
      return Response.json({ error: 'attribute_value_not_found', message: 'Attribute value not found' }, { status: 404 });
    }
    if (expected != null && Number(expected) !== (current ?? 0)) {
      return Response.json({ error: 'attribute_value_conflict', message: 'Attribute value changed; reload and retry' }, { status: 409 });
    }
    const superseded = current === undefined ? undefined : { id: current, value: { type: 'integer', integer: days.get(person) } };
    if (body) {
      ids.set(person, ++next);
      days.set(person, body.value.integer);
    } else {
      ids.delete(person);
      days.delete(person);
    }
    return Response.json({ value: body ? { id: next } : undefined, superseded });
  });
  return { client, days, requests };
}

it('undoes two actions in a row, newest first, back to no list', async () => {
  const { client, days } = server(new Map());
  const yearly = await writeContactLists(client, [{ id: 7, days: 365 }]);
  const often = await writeContactLists(client, [{ id: 7, days: 21 }]);
  expect((await writeContactLists(client, often.undo)).error).toBeNull();
  expect(days.get(7)).toBe(365);
  expect((await writeContactLists(client, yearly.undo)).error).toBeNull();
  expect(days.has(7)).toBe(false);
});

it.each([
  { elsewhere: 'moved to another list', change: 60 },
  { elsewhere: 'taken off their list', change: null },
])('undoes everybody when one person was $elsewhere', async ({ change }) => {
  const { client, days } = server(new Map([[8, 45]]));
  const set = await writeContactLists(client, [{ id: 7, days: 365 }, { id: 8, days: 365 }]);
  await writeContactLists(client, [{ id: 7, days: change }]);
  expect(await writeContactLists(client, set.undo)).toMatchObject({ error: null });
  expect([...days]).toEqual([[8, 45]]);
});

it.each([
  { before: null, days: 60 },
  { before: 45, days: 60 },
  { before: 60, days: null },
])('undoes $before → $days by writing back what was there', async ({ before, days }) => {
  const held = server(new Map(before === null ? [] : [[7, before]]));
  const result = await writeContactLists(held.client, [{ id: 7, days }]);
  expect(result).toEqual({ undo: [{ id: 7, days: before }], already: [], error: null });
  expect((await writeContactLists(held.client, result.undo)).error).toBeNull();
  expect(held.days.get(7) ?? null).toBe(before);
  expect(held.requests).toHaveLength(2);
  for (const [index, request] of held.requests.entries()) {
    const url = new URL(request.url);
    expect(url.pathname).toBe('/api/v1/people/7/attributes/contact_frequency');
    expect(url.search).toBe('');
    const interval = index ? before : days;
    expect(request.method).toBe(interval === null ? 'DELETE' : 'PUT');
    if (interval !== null) {
      expect(await request.json()).toEqual({ source: 'user', value: { type: 'integer', integer: interval } });
    }
  }
});

it('stops at the first failure and returns undo only for completed writes', async () => {
  const paths: string[] = [];
  const client = createAPIClient(async input => {
    paths.push(new URL(input instanceof Request ? input.url : String(input)).pathname);
    if (paths.length === 2) return Response.json({ message: 'Conflict' }, { status: 409 });
    return Response.json({ value: { id: 42 } });
  });
  const changes = [7, 8, 9].map(id => ({ id, days: CONTACT_LISTS[1].days }));
  expect(await writeContactLists(client, changes)).toEqual({
    undo: [{ id: 7, days: null }], already: [], error: 'Conflict',
  });
  expect(paths).toEqual([7, 8].map(id => `/api/v1/people/${id}/attributes/contact_frequency`));
});

it('leaves an absent interval and a matching interval out of Undo', async () => {
  const { client } = server(new Map([[8, 60]]));
  expect(await writeContactLists(client, [{ id: 7, days: null }, { id: 8, days: 60 }]))
    .toEqual({ undo: [], already: [7, 8], error: null });
});
