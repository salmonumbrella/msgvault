import { dismissFlash, getFlashes } from '@kenn-io/kit-ui';
import { afterEach, expect, it, vi } from 'vitest';
import { createAPIClient } from './api/client';
import { AskHistory } from './ask-history.svelte';

const row = { id: 1, question: 'Lisbon', result_count: 2, run_count: 3, pinned: true, last_run_at: '2026-12-01' };
const other = { ...row, id: 2, question: 'Porto' };
const busy = () => Response.json({ error: 'operation_in_progress' }, { status: 503 });

function heldResponse() {
  let resolve!: (response: Response) => void;
  const promise = new Promise<Response>(finish => { resolve = finish; });
  return { promise, resolve };
}

function setup() {
  const fetchFn = vi.fn<typeof fetch>();
  const stage = vi.fn((message: string, undo: () => Promise<void>, expire: () => void, duration: number) => ({
    message, undo, expire, duration, cancel: vi.fn(),
  }));
  const history = new AskHistory(createAPIClient(fetchFn), (...args) => stage(...args).cancel);
  return { history, fetchFn, stage, latest: () => stage.mock.results.at(-1)!.value };
}

afterEach(() => dismissFlash());

it('retries only busy saves and stops at ten attempts', async () => {
  const { history, fetchFn } = setup();
  fetchFn.mockResolvedValueOnce(busy()).mockResolvedValueOnce(new Response(null, { status: 503 }));
  await history.save('Lisbon', 2);
  expect(fetchFn).toHaveBeenCalledTimes(2);
  fetchFn.mockClear().mockImplementation(async () => busy());
  await history.save('Porto', 0);
  expect(fetchFn).toHaveBeenCalledTimes(10);
});

it('offers one Undo for both questions and restores only the refused delete on expiry', async () => {
  const { history, fetchFn, stage, latest } = setup();
  const rows = [row, other];
  fetchFn.mockResolvedValueOnce(Response.json({ entries: rows }));
  await history.load();
  for (const entry of rows) history.remove(entry);
  expect(history.entries).toEqual([]);
  expect(stage.mock.results.filter(({ value }) => !value.cancel.mock.calls.length)).toHaveLength(1);
  expect(latest().message).toBe('Questions deleted');
  await latest().undo();
  expect(history.entries).toEqual(rows);
  await history.settle();
  expect(fetchFn).toHaveBeenCalledOnce();

  const first = heldResponse();
  fetchFn.mockClear().mockReturnValueOnce(first.promise).mockRejectedValueOnce(new Error());
  for (const entry of rows) history.remove(entry);
  expect(latest().duration).toBe(10_000);
  expect(fetchFn).not.toHaveBeenCalled();
  latest().expire();
  await vi.waitFor(() => expect(fetchFn).toHaveBeenCalledTimes(2));
  const settled = history.settle();
  first.resolve(new Response(null, { status: 404 }));
  expect(await settled).toBe(false);
  expect(fetchFn.mock.calls.map(([req]) => req)).toMatchObject(rows.map(({ id }) => ({
    method: 'DELETE', keepalive: true, url: expect.stringMatching(new RegExp(`history/${id}$`)),
  })));
  expect(history.entries).toEqual([other]);
  expect(getFlashes()[0]?.message).toBe('Could not delete question');
});

it('keeps a re-asked question without extending Undo or cancelling a newer delete', async () => {
  const { history, fetchFn, latest } = setup();
  const saved = { ...row, run_count: 4 };
  fetchFn.mockResolvedValueOnce(Response.json({ entries: [row, other] }))
    .mockResolvedValueOnce(Response.json(saved))
    .mockResolvedValueOnce(Response.json({ entries: [saved, other] }))
    .mockResolvedValueOnce(new Response(null, { status: 404 }));
  await history.load();
  history.remove(row);
  history.remove(other);
  const message = latest();
  await history.save(row.question, 2);
  expect(history.entries).toEqual([saved]);
  expect(message.cancel).not.toHaveBeenCalled();
  message.expire();
  expect(await history.settle()).toBe(true);
  expect(fetchFn).toHaveBeenCalledTimes(4);
  expect(fetchFn.mock.calls[3]![0]).toMatchObject({ method: 'DELETE', url: expect.stringMatching(/history\/2$/) });

  for (const timing of ['before POST', 'Undo and delete again', 'expire during POST']) {
    const { history, fetchFn, latest } = setup();
    const post = heldResponse();
    fetchFn.mockResolvedValueOnce(Response.json({ entries: [row] })).mockReturnValueOnce(post.promise);
    await history.load();
    if (timing !== 'before POST') history.remove(row);
    const save = history.save(row.question, 2);
    if (timing === 'before POST') history.remove(row);
    await vi.waitFor(() => expect(fetchFn).toHaveBeenCalledTimes(2));
    const retry = timing === 'Undo and delete again';
    if (retry) {
      await latest().undo();
      history.remove(row);
      latest().expire();
      fetchFn.mockResolvedValueOnce(Response.json(saved));
    }
    const expires = timing === 'expire during POST';
    if (expires) latest().expire();
    fetchFn.mockImplementation(async input => (input as Request).method === 'GET'
      ? Response.json({ entries: [saved] }) : new Response(null, { status: 204 }));
    post.resolve(retry ? busy() : Response.json(saved));
    await save;
    await history.settle();
    const methods = fetchFn.mock.calls.map(([req]) => (req as Request).method);
    const writes = retry ? ['POST', 'POST'] : ['POST'];
    if (!expires) writes.push('DELETE');
    expect(methods.filter(method => method !== 'GET'), timing).toEqual(writes);
    expect(history.entries, timing).toEqual(expires ? [saved] : []);
  }
});

it('reloads the history after unpinning a question', async () => {
  const { history, fetchFn } = setup();
  const unpinned = { ...row, pinned: false };
  fetchFn.mockResolvedValueOnce(Response.json({ entries: [row] }))
    .mockResolvedValueOnce(Response.json(unpinned))
    .mockResolvedValueOnce(Response.json({ entries: [other, unpinned] }));
  await history.load();
  await history.setPinned(row);
  expect(await (fetchFn.mock.calls[1]![0] as Request).json()).toEqual({ pinned: false });
  expect(history.entries).toEqual([other, unpinned]);
});

it('finishes busy retries and the next queued save in order before clearing', async () => {
  const { history, fetchFn, latest } = setup();
  const post = heldResponse();
  fetchFn.mockReturnValueOnce(post.promise)
    .mockResolvedValueOnce(Response.json(other))
    .mockResolvedValueOnce(Response.json({ ...row, id: 3, question: 'Madrid' }))
    .mockResolvedValueOnce(new Response(null, { status: 204 }));
  history.remove(row);
  const first = history.save(other.question, 2);
  await vi.waitFor(() => expect(fetchFn).toHaveBeenCalledOnce());
  const second = history.save('Madrid', 2);
  const clear = history.clear();
  expect(fetchFn).toHaveBeenCalledOnce();
  post.resolve(busy());
  await Promise.all([first, second]);
  expect(await clear).toBe(true);
  expect(latest().cancel).toHaveBeenCalledOnce();
  await history.settle();
  const requests = fetchFn.mock.calls.map(([req]) => req as Request);
  expect(requests.map(req => req.method)).toEqual(['POST', 'POST', 'POST', 'DELETE']);
  expect(await Promise.all(requests.slice(0, 3).map(async req => (await req.json()).question)))
    .toEqual([other.question, other.question, 'Madrid']);
  expect(history.entries).toEqual([]);
});

it('does not reload after the panel closes', async () => {
  const { history, fetchFn } = setup();
  fetchFn.mockResolvedValueOnce(Response.json({ entries: [row] })).mockResolvedValueOnce(Response.json(row));
  await history.load();
  history.close();
  await history.save(row.question, 2);
  expect(fetchFn).toHaveBeenCalledTimes(2);
  expect(history.entries).toBeUndefined();
});
