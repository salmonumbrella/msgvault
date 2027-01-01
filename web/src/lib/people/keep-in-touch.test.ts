import { expect, it } from 'vitest';
import { createAPIClient } from '../api/client';
import { frequencyLabel } from '../directory/labels';
import { CONTACT_LISTS, writeContactLists } from './keep-in-touch';

it('labels preset and custom intervals without a due date', () => {
  expect(frequencyLabel({ list: 'B', frequency_days: 60 })).toBe('List B');
  expect(frequencyLabel({ frequency_days: 45 })).toBe('Every 45 days');
});

it.each([
  { before: null, days: 60 },
  { before: 45, days: 60 },
  { before: 60, days: null },
])('undoes $before → $days against the written version', async ({ before, days }) => {
  const requests: Request[] = [];
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    requests.push(request);
    const previous = requests.length === 1 ? before : days;
    return Response.json({
      value: request.method === 'PUT' ? { id: 42 } : undefined,
      superseded: previous ? { value: { type: 'integer', integer: previous } } : undefined,
    });
  });
  const result = await writeContactLists(client, [{ id: 7, days }]);
  expect(result.error).toBeNull();
  expect((await writeContactLists(client, result.undo)).error).toBeNull();
  expect(requests).toHaveLength(2);
  for (const [index, request] of requests.entries()) {
    const url = new URL(request.url);
    expect(url.pathname).toBe('/api/v1/people/7/attributes/contact_frequency');
    const interval = index ? before : days;
    if (interval === null) {
      expect(request.method).toBe('DELETE');
      expect(url.searchParams.get('expected_value_id')).toBe(index ? '42' : null);
    } else {
      expect(request.method).toBe('PUT');
      expect(await request.json()).toEqual({
        source: 'user', value: { type: 'integer', integer: interval },
        ...(index ? { expected_value_id: days === null ? 0 : 42 } : {}),
      });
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
    undo: [{ id: 7, days: null, expectedValueID: 42 }], error: 'Conflict',
  });
  expect(paths).toEqual([7, 8].map(id => `/api/v1/people/${id}/attributes/contact_frequency`));
});
