import { afterEach, expect, it, vi } from 'vitest';
import { createAPIClient } from '../api/client';
import { requestOf } from '../directory/entity-fixtures.test-support';
import { ResearchController } from './research-controller.svelte';

const provider = { name: 'Local', fingerprint: 'abc', consent: true, waiting: false };
const page = { enrichment_enabled: true, providers: [provider], attempts: [] };
const waiting = { ...page, providers: [{ ...provider, waiting: true, notice: 'Waiting: no API key' }] };
const succeeded = (id: number) => ({ attempt: { id, state: 'succeeded' } });

function harness(...answers: (Response | Promise<Response> | Error)[]) {
  const calls: Request[] = [];
  const changed = vi.fn();
  const controller = new ResearchController(createAPIClient(async input => {
    calls.push(requestOf(input));
    const answer = answers.shift();
    if (answer instanceof Error) throw answer;
    return answer ?? Response.json(page);
  }), changed);
  return { controller, calls, changed };
}

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

it('retries a failed read five seconds after an accepted start', async () => {
  vi.useFakeTimers();
  const { controller, calls } = harness(Response.json(page), Response.json({ run_id: 3 }, { status: 202 }),
    Response.json({ message: 'Busy' }, { status: 503 }), Response.json(waiting));
  await controller.setPerson(7);
  await controller.start('abc');
  expect(controller.error).toBe('Busy.');
  await vi.advanceTimersByTimeAsync(5000);
  expect(calls).toHaveLength(4);
  expect(controller.data).toEqual(waiting);
  expect(controller.error).toBeUndefined();
  controller.destroy();
});

it('refreshes the person once when a lookup succeeds before the first read after start', async () => {
  const result = { ...page, attempts: [succeeded(2), succeeded(1)] };
  const { controller, changed } = harness(Response.json({ ...page, attempts: [succeeded(1)] }),
    Response.json({ run_id: 3 }, { status: 202 }), Response.json(result), Response.json(result));
  await controller.setPerson(7);
  expect(changed).not.toHaveBeenCalled();
  await controller.start('abc');
  expect(changed).toHaveBeenCalledTimes(1);
  await controller.refresh();
  expect(changed).toHaveBeenCalledTimes(1);
});

it('stops polling after five minutes and restarts the window on retry', async () => {
  vi.useFakeTimers();
  const { controller, calls } = harness(...Array.from({ length: 130 }, () => Response.json(waiting)));
  await controller.setPerson(7);
  await vi.advanceTimersByTimeAsync(310000);
  expect(calls).toHaveLength(61);
  await controller.refresh();
  await vi.advanceTimersByTimeAsync(310000);
  expect(calls).toHaveLength(122);
  controller.destroy();
});

it('refreshes the person when a link save response is lost', async () => {
  const { controller, changed } = harness(Response.json(page), new Error('Connection lost'), Response.json(page));
  await controller.setPerson(7);
  await controller.saveLink(9);
  expect(controller.actionError).toBe('Unable to update lookups.');
  expect(changed).toHaveBeenCalledOnce();
});

it('uses a new key after a lost response when history shows the finished lookup', async () => {
  const finished = { ...page, attempts: [succeeded(1)] };
  const { controller, calls } = harness(Response.json(page), new Error('Connection lost'), Response.json(finished),
    Response.json({ run_id: 2 }, { status: 202 }), Response.json(waiting));
  await controller.setPerson(7);
  await controller.start('abc');
  expect(controller.actionError).toBe('Unable to update lookups.');
  expect(controller.data).toEqual(finished);
  await controller.start('abc');
  controller.destroy();
  const first = await calls[1].json();
  const next = await calls[3].json();
  expect(first.idempotency_key).toBeTruthy();
  expect(next.idempotency_key).toBeTruthy();
  expect(next.idempotency_key).not.toBe(first.idempotency_key);
});

it('tracks before starting another lookup with the same provider without crypto.randomUUID', async () => {
  vi.stubGlobal('crypto', { getRandomValues: crypto.getRandomValues.bind(crypto) });
  const { controller, calls, changed } = harness(Response.json(page),
    Response.json({ error: 'research_not_tracked' }, { status: 409 }), Response.json(page),
    Response.json({ tracked: true }), Response.json({ run_id: 2 }, { status: 202 }));
  await controller.setPerson(7);
  await controller.start('abc');
  expect(controller.needsTracking).toBe('abc');
  await controller.trackAndStart();
  expect(changed).toHaveBeenCalledTimes(1);
  const writes = calls.filter(call => call.method !== 'GET');
  expect(writes.map(call => new URL(call.url).pathname)).toEqual(
    ['research/runs', 'tracking', 'research/runs'].map(path => '/api/v1/people/7/' + path));
  expect(await writes[1].json()).toEqual({ tracked: true });
  expect(writes[0].method).toBe('POST');
  const first = await writes[0].json();
  expect(first.idempotency_key).toBeTruthy();
  expect(first).toEqual({ profile_fingerprint: 'abc', idempotency_key: expect.any(String) });
  const tracked = await writes[2].json();
  expect(tracked.profile_fingerprint).toBe('abc');
  expect(tracked.idempotency_key).not.toBe(first.idempotency_key);
  expect(controller.needsTracking).toBeUndefined();
});

it('finishes a write only after the read that replaced its own has answered', async () => {
  const taken = { ...page, attempts: [{ ...succeeded(3), outcome: 'Taken back: you said this is another person' }] };
  let first!: (response: Response) => void;
  let second!: (response: Response) => void;
  const { controller, calls } = harness(Response.json(page), Response.json({ attempt_id: 3, removed: [], kept: [] }),
    new Promise<Response>(done => { first = done; }), new Promise<Response>(done => { second = done; }));
  await controller.setPerson(7);
  let finished = false;
  const write = controller.takeBack(3).then(() => { finished = true; });
  await vi.waitFor(() => expect(calls).toHaveLength(3));
  // The person page reloads after a write, which reads the history again.
  const reread = controller.refresh();
  first(Response.json(page));
  await new Promise(done => setTimeout(done));
  expect(finished).toBe(false);
  second(Response.json(taken));
  await Promise.all([write, reread]);
  expect(controller.data).toEqual(taken);
});

it('drops late answers when the person changes', async () => {
  let resolve!: (response: Response) => void;
  const late = new Promise<Response>(done => { resolve = done; });
  const { controller } = harness(late, Response.json(page));
  const first = controller.setPerson(7);
  await controller.setPerson(8);
  resolve(Response.json(waiting));
  await first;
  expect(controller.data).toEqual(page);
});

it('does not start a lookup if the person changes while tracking', async () => {
  let resolve!: (response: Response) => void;
  const tracking = new Promise<Response>(done => { resolve = done; });
  const { controller, calls, changed } = harness(Response.json(page),
    Response.json({ error: 'research_not_tracked' }, { status: 409 }), Response.json(page), tracking);
  await controller.setPerson(7);
  await controller.start('abc');
  const pending = controller.trackAndStart();
  await controller.setPerson(8);
  resolve(Response.json({ tracked: true }));
  await pending;
  expect(calls.filter(call => call.method === 'POST')).toHaveLength(1);
  expect(changed).not.toHaveBeenCalled();
});
