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

const six = Array.from({ length: 6 }, (_, i) => ({ ...row, id: i + 1, question: `Question ${i + 1}` }));

it('restores all six questions with one Undo', async () => {
  const { history, fetchFn, stage, latest } = setup();
  fetchFn.mockResolvedValueOnce(Response.json({ entries: six }));
  await history.load();
  for (const entry of six) history.remove(entry);
  expect(history.entries).toEqual([]);
  expect(stage.mock.results.filter(({ value }) => !value.cancel.mock.calls.length)).toHaveLength(1);
  expect(latest().message).toBe('Questions deleted');
  await latest().undo();
  expect(history.entries).toEqual(six);
  await history.settle();
  expect(fetchFn).toHaveBeenCalledOnce();
});

it('sends six DELETEs once when the ten-second Undo expires', async () => {
  const { history, fetchFn, latest } = setup();
  fetchFn.mockImplementation(async () => new Response(null, { status: 404 }));
  for (const entry of six) history.remove(entry);
  expect(latest().duration).toBe(10_000);
  expect(fetchFn).not.toHaveBeenCalled();
  latest().expire();
  expect(await history.settle()).toBe(true);
  expect(fetchFn.mock.calls.map(([req]) => req)).toMatchObject(six.map(({ id }) => ({
    method: 'DELETE', keepalive: true, url: expect.stringMatching(new RegExp(`history/${id}$`)),
  })));
});

it('sends all three staged DELETEs before the first response arrives', async () => {
  const { history, fetchFn, latest } = setup();
  const first = heldResponse();
  fetchFn.mockReturnValueOnce(first.promise).mockImplementation(async () => new Response(null, { status: 204 }));
  for (const entry of six.slice(0, 3)) history.remove(entry);
  latest().expire();
  await vi.waitFor(() => expect(fetchFn).toHaveBeenCalled());
  const sent = fetchFn.mock.calls.map(([req]) => (req as Request).method);
  first.resolve(new Response(null, { status: 204 }));
  await history.settle();
  expect(sent).toEqual(['DELETE', 'DELETE', 'DELETE']);
});

it('keeps a re-asked question without extending Undo for the others', async () => {
  const { history, fetchFn, latest } = setup();
  fetchFn.mockResolvedValueOnce(Response.json(row)).mockResolvedValueOnce(new Response(null, { status: 204 }));
  history.remove(row);
  history.remove(other);
  const message = latest();
  await history.save(row.question, 2);
  expect(message.cancel).not.toHaveBeenCalled();
  message.expire();
  await history.settle();
  expect(fetchFn.mock.calls[1]![0]).toMatchObject({ method: 'DELETE', keepalive: true, url: expect.stringMatching(/history\/2$/) });
  expect(fetchFn).toHaveBeenCalledTimes(2);
});

it('restores a refused delete and reports the failure', async () => {
  const { history, fetchFn } = setup();
  fetchFn.mockResolvedValueOnce(Response.json({ entries: [row] })).mockRejectedValueOnce(new Error());
  await history.load();
  history.remove(row);
  expect(await history.settle()).toBe(false);
  expect(history.entries).toEqual([row]);
  expect(getFlashes()[0]?.message).toBe('Could not delete question');
});

it('cancels a pending deletion on save and reloads after unpinning evicts the row', async () => {
  const { history, fetchFn } = setup();
  const saved = { ...row, run_count: 4 };
  fetchFn.mockResolvedValueOnce(Response.json({ entries: [row] })).mockResolvedValueOnce(Response.json(saved))
    .mockResolvedValueOnce(Response.json({ entries: [saved] })).mockResolvedValueOnce(Response.json({ ...saved, pinned: false }))
    .mockResolvedValueOnce(Response.json({ entries: [] }));
  await history.load();
  history.remove(row);
  await history.save('Lisbon', 2);
  await history.settle();
  expect(history.entries).toEqual([saved]);
  await history.setPinned(saved);
  expect(history.entries).toEqual([]);
  expect(fetchFn.mock.calls.map(([req]) => (req as Request).method)).toEqual(['GET', 'POST', 'GET', 'PATCH', 'GET']);
});

it('sends a newer delete even when an earlier save finishes during Undo', async () => {
  const { history, fetchFn } = setup();
  const post = heldResponse();
  fetchFn.mockResolvedValueOnce(Response.json({ entries: [row] }))
    .mockReturnValueOnce(post.promise)
    .mockResolvedValueOnce(Response.json({ entries: [row] }))
    .mockResolvedValueOnce(new Response(null, { status: 204 }));
  await history.load();
  const save = history.save(row.question, 2);
  history.remove(row);
  post.resolve(Response.json(row));
  await save;
  await history.settle();
  expect(fetchFn).toHaveBeenLastCalledWith(expect.objectContaining({ method: 'DELETE', url: expect.stringMatching(/history\/1$/) }));
  expect(history.entries).toEqual([]);
});

it('honors a second delete after Undo while a re-ask is in flight', async () => {
  const { history, fetchFn, latest } = setup();
  const post = heldResponse();
  fetchFn.mockResolvedValueOnce(Response.json({ entries: [row] }))
    .mockReturnValueOnce(post.promise)
    .mockResolvedValueOnce(Response.json({ entries: [row] }))
    .mockResolvedValueOnce(new Response(null, { status: 204 }));
  await history.load();
  history.remove(row);
  const save = history.save(row.question, 2);
  await vi.waitFor(() => expect(fetchFn).toHaveBeenCalledTimes(2));
  await latest().undo();
  history.remove(row);
  post.resolve(Response.json(row));
  await save;
  latest().expire();
  await history.settle();
  expect(fetchFn.mock.calls.map(([req]) => (req as Request).method)).toEqual(['GET', 'POST', 'GET', 'DELETE']);
  expect(history.entries).toEqual([]);
});

it('keeps Lisbon when Undo expires while its new save is in flight', async () => {
  const { history, fetchFn, latest } = setup();
  const post = heldResponse();
  fetchFn.mockResolvedValueOnce(Response.json({ entries: [row] })).mockReturnValueOnce(post.promise)
    .mockImplementation(async () => Response.json({ entries: [row] }));
  await history.load();
  history.remove(row);
  const save = history.save(row.question, 2);
  await vi.waitFor(() => expect(fetchFn).toHaveBeenCalledTimes(2));
  latest().expire();
  post.resolve(Response.json(row));
  await Promise.all([save, history.settle()]);
  expect(fetchFn.mock.calls.map(([req]) => (req as Request).method)).toEqual(['GET', 'POST', 'GET']);
  expect(history.entries).toEqual([row]);
});

it('keeps the busy and queued questions saved when Clear is refused', async () => {
  const { history, fetchFn } = setup();
  const post = heldResponse();
  const saved: string[] = [];
  fetchFn.mockReturnValueOnce(post.promise).mockImplementation(async input => {
    const request = input as Request;
    if (request.method === 'DELETE') return busy();
    const { question } = await request.json();
    saved.push(question);
    return Response.json(question === row.question ? row : other);
  });
  const first = history.save(row.question, 2);
  await vi.waitFor(() => expect(fetchFn).toHaveBeenCalledOnce());
  const second = history.save(other.question, 2);
  const clear = history.clear();
  post.resolve(busy());
  await Promise.all([first, second]);
  expect(await clear).toBe(false);
  expect(saved).toEqual([row.question, other.question]);
});

it('finishes busy retries before clearing', async () => {
  const { history, fetchFn, latest } = setup();
  const post = heldResponse();
  fetchFn.mockReturnValueOnce(post.promise).mockResolvedValueOnce(Response.json(other)).mockResolvedValueOnce(new Response(null, { status: 204 }));
  history.remove(row);
  const save = history.save('Porto', 2);
  await vi.waitFor(() => expect(fetchFn).toHaveBeenCalledOnce());
  const clear = history.clear();
  expect(fetchFn).toHaveBeenCalledOnce();
  post.resolve(busy());
  await save;
  expect(await clear).toBe(true);
  expect(latest().cancel).toHaveBeenCalledOnce();
  await history.settle();
  expect(fetchFn.mock.calls.map(([req]) => (req as Request).method)).toEqual(['POST', 'POST', 'DELETE']);
  expect(history.entries).toEqual([]);
});

it('deletes after the last POST when a busy save is retried', async () => {
  const { history, fetchFn, latest } = setup();
  fetchFn.mockImplementation(async input => {
    if ((input as Request).method === 'GET') return Response.json({ entries: [row] });
    if ((input as Request).method === 'DELETE') return new Response(null, { status: 204 });
    if (history.entries?.length) {
      history.remove(row);
      latest().expire();
      return busy();
    }
    return Response.json(row);
  });
  await history.load();
  await history.save(row.question, 2);
  await history.settle();
  expect(fetchFn.mock.calls.map(([req]) => (req as Request).method).filter(method => method !== 'GET'))
    .toEqual(['POST', 'POST', 'DELETE']);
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
