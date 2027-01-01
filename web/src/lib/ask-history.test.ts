import { dismissFlash, getFlashes, runFlashAction, showFlash } from '@kenn-io/kit-ui';
import { afterEach, expect, it, vi } from 'vitest';
import { createAPIClient } from './api/client';
import { AskHistory } from './ask-history.svelte';

const row = { id: 1, question: 'Lisbon', result_count: 2, run_count: 3, pinned: true, last_run_at: '2026-12-01' };
const other = { ...row, id: 2, question: 'Porto' };
const busy = () => Response.json({ error: 'operation_in_progress' }, { status: 503 });

function setup() {
  vi.useFakeTimers();
  const fetchFn = vi.fn<typeof fetch>();
  const history = new AskHistory(createAPIClient(fetchFn), (message, undo, expire, duration) => {
    const id = showFlash(message, { durationMs: duration, action: { label: 'Undo', onclick: undo } });
    const timer = setTimeout(expire, duration);
    return () => {
      clearTimeout(timer);
      dismissFlash(id);
    };
  });
  return { history, fetchFn };
}

afterEach(() => {
  dismissFlash();
  vi.useRealTimers();
});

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
  const { history, fetchFn } = setup();
  fetchFn.mockResolvedValueOnce(Response.json({ entries: six }));
  await history.load();
  for (const entry of six) history.remove(entry);
  expect(history.entries).toEqual([]);
  expect(getFlashes().map(flash => flash.message)).toEqual(['6 questions deleted']);
  runFlashAction(getFlashes()[0]!.id);
  expect(history.entries).toEqual(six);
  await vi.advanceTimersByTimeAsync(10_000);
  expect(fetchFn).toHaveBeenCalledOnce();
});

it('sends six DELETEs once, ten seconds after the last deletion', async () => {
  const { history, fetchFn } = setup();
  fetchFn.mockImplementation(async () => new Response(null, { status: 404 }));
  for (const entry of six) {
    await vi.advanceTimersByTimeAsync(500);
    history.remove(entry);
  }
  await vi.advanceTimersByTimeAsync(9999);
  expect(fetchFn).not.toHaveBeenCalled();
  await vi.advanceTimersByTimeAsync(1);
  expect(fetchFn.mock.calls.map(([req]) => req)).toMatchObject(six.map(({ id }) => ({
    method: 'DELETE', keepalive: true, url: expect.stringMatching(new RegExp(`history/${id}$`)),
  })));
  expect(await history.settle()).toBe(true);
  expect(fetchFn).toHaveBeenCalledTimes(6);
});

it('keeps a re-asked question without extending Undo for the others', async () => {
  const { history, fetchFn } = setup();
  fetchFn.mockResolvedValueOnce(Response.json(row)).mockResolvedValueOnce(new Response(null, { status: 204 }));
  history.remove(row);
  history.remove(other);
  await vi.advanceTimersByTimeAsync(5000);
  await history.save(row.question, 2);
  expect(getFlashes().map(flash => flash.message)).toEqual(['Question deleted']);
  await vi.advanceTimersByTimeAsync(5000);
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
  await vi.advanceTimersByTimeAsync(10_000);
  expect(history.entries).toEqual([saved]);
  await history.setPinned(saved);
  expect(history.entries).toEqual([]);
  expect(fetchFn.mock.calls.map(([req]) => (req as Request).method)).toEqual(['GET', 'POST', 'GET', 'PATCH', 'GET']);
});

it('sends a newer delete even when an earlier save finishes during Undo', async () => {
  const { history, fetchFn } = setup();
  let finish!: (response: Response) => void;
  fetchFn.mockResolvedValueOnce(Response.json({ entries: [row] }))
    .mockReturnValueOnce(new Promise(resolve => { finish = resolve; }))
    .mockResolvedValueOnce(Response.json({ entries: [row] }))
    .mockResolvedValueOnce(new Response(null, { status: 204 }));
  await history.load();
  const save = history.save(row.question, 2);
  history.remove(row);
  finish(Response.json(row));
  await save;
  await vi.advanceTimersByTimeAsync(10_000);
  expect(fetchFn).toHaveBeenLastCalledWith(expect.objectContaining({ method: 'DELETE', url: expect.stringMatching(/history\/1$/) }));
  expect(history.entries).toEqual([]);
});

it('stops older retries and pending deletes after clear', async () => {
  const { history, fetchFn } = setup();
  let finish!: (response: Response) => void;
  fetchFn.mockReturnValueOnce(new Promise(resolve => { finish = resolve; })).mockResolvedValueOnce(new Response(null, { status: 204 }));
  history.remove(row);
  const save = history.save('Porto', 2);
  expect(await history.clear()).toBe(true);
  finish(busy());
  await save;
  await vi.advanceTimersByTimeAsync(10_000);
  expect(fetchFn).toHaveBeenCalledTimes(2);
  expect(history.entries).toEqual([]);
});
