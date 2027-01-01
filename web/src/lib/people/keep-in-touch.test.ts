import { expect, it } from 'vitest';
import { createAPIClient } from '../api/client';
import { CONTACT_LISTS, writeContactLists } from './keep-in-touch';

function server(days: Map<number, number>) {
  const requests: Request[] = [];
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    requests.push(request.clone());
    const url = new URL(request.url);
    const person = Number(url.pathname.split('/')[4]);
    const body = request.method === 'PUT' ? await request.json() as { value: { integer: number } } : undefined;
    if (!body && !days.has(person)) {
      return Response.json({ error: 'attribute_value_not_found', message: 'Attribute value not found' }, { status: 404 });
    }
    const superseded = days.has(person) ? { id: person, value: { type: 'integer', integer: days.get(person) } } : undefined;
    if (body) days.set(person, body.value.integer);
    else days.delete(person);
    return Response.json({ value: body ? { id: 100 + requests.length } : undefined, superseded });
  });
  return { client, days, requests };
}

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
