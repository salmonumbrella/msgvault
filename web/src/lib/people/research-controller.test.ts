import { afterEach, expect, it, vi } from 'vitest';
import { createAPIClient } from '../api/client';
import { requestOf } from '../directory/entity-fixtures.test-support';
import { ResearchController } from './research-controller.svelte';

const provider = { name: 'Local', fingerprint: 'abc', consent: true, waiting: false };
const page = { enrichment_enabled: true, providers: [provider], attempts: [] };
const waiting = { ...page, providers: [{ ...provider, waiting: true, notice: 'Waiting: no API key' }] };
const citation = { id: 9, canonical_url: 'https://example.test/' };

function harness(...answers: (Response | Promise<Response>)[]) {
  const calls: Request[] = [];
  const changed = vi.fn();
  const controller = new ResearchController(createAPIClient(async input => {
    calls.push(requestOf(input));
    return answers.shift() ?? Response.json(page);
  }), changed);
  return { controller, calls, changed };
}

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

it.each(['mount', 'start'])('polls visible waiting work after %s until the result appears', async mode => {
  vi.useFakeTimers();
  const hidden = vi.spyOn(document, 'hidden', 'get').mockReturnValue(true);
  const result = { ...page, attempts: [{ outcome: 'Found', findings: [{ action: 'retained' }], citations: [citation] }] };
  const { controller, calls, changed } = harness(
    ...(mode === 'start' ? [Response.json(page), Response.json({ run_id: 3 }, { status: 202 })] : []),
    Response.json(waiting), Response.json(result),
  );
  await controller.setPerson(7);
  if (mode === 'start') {
    await controller.start('abc');
    expect(changed).not.toHaveBeenCalled();
  }
  expect(controller.data).toEqual(waiting);
  const before = calls.length;
  await vi.advanceTimersByTimeAsync(10000);
  expect(calls).toHaveLength(before);
  hidden.mockReturnValue(false);
  await vi.advanceTimersByTimeAsync(5000);
  expect(controller.data).toEqual(result);
  expect(changed).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(10000);
  expect(calls).toHaveLength(before + 1);
  controller.destroy();
});

it('starts without crypto.randomUUID on plain HTTP', async () => {
  vi.stubGlobal('crypto', { getRandomValues: crypto.getRandomValues.bind(crypto) });
  const { controller, calls } = harness(Response.json(page), Response.json({ run_id: 3 }, { status: 202 }));
  await controller.setPerson(7);
  await controller.start('abc');
  expect(calls[1].method).toBe('POST');
  expect((await calls[1].json()).idempotency_key).toBeTruthy();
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

it('reuses an uncertain start key, then tracks before starting the same lookup', async () => {
  const { controller, calls, changed } = harness(Response.json(page),
    Response.json({ message: 'Busy' }, { status: 503 }), Response.json(page),
    Response.json({ error: 'research_not_tracked' }, { status: 409 }), Response.json(page),
    Response.json({ tracked: true }), Response.json({ run_id: 2 }, { status: 202 }));
  await controller.setPerson(7);
  await controller.start('abc');
  expect(controller.actionError).toBe('Busy.');
  await controller.start('abc');
  expect(controller.needsTracking).toBe('abc');
  await controller.trackAndStart();
  expect(changed).toHaveBeenCalledTimes(1);
  const writes = calls.filter(call => call.method !== 'GET');
  expect(writes.map(call => new URL(call.url).pathname)).toEqual(
    ['research/runs', 'research/runs', 'tracking', 'research/runs'].map(path => '/api/v1/people/7/' + path));
  expect(await writes[2].json()).toEqual({ tracked: true });
  const first = await writes[0].json();
  expect(first).toEqual({ profile_fingerprint: 'abc', idempotency_key: expect.any(String) });
  expect(await writes[1].json()).toEqual(first);
  expect(await writes[3].json()).toEqual(first);
  expect(controller.needsTracking).toBeUndefined();
});

it.each([201, 409])('refreshes the profile and research after saving a link (%i)', async status => {
  const history = { ...page, attempts: [{ citations: [{ ...citation, saved: true }] }] };
  const { controller, calls, changed } = harness(Response.json(page),
    Response.json(status === 409 ? { error: 'contact_point_exists' } : {}, { status }), Response.json(history));
  await controller.setPerson(7);
  await controller.saveLink(citation.id);
  expect(calls[1].url).toContain('/research/citations/9/link');
  expect(controller.data).toEqual(history);
  expect(changed).toHaveBeenCalledTimes(1);
  expect(controller.actionError).toBeUndefined();
});

it.each([{ removed: ['Location'], kept: ['Role'] }, { removed: [], kept: [] }])('returns take-back labels and refreshes history %o', async labels => {
  const result = { attempt_id: 3, ...labels };
  const history = { ...page, attempts: [{ outcome: 'Nothing saved: you said this is another person' }, { outcome: 'Taken back: you said this is another person' }] };
  const { controller, changed, calls } = harness(Response.json(page), Response.json(result), Response.json(history));
  await controller.setPerson(7);
  await controller.takeBack(3);
  expect(calls[1].url).toContain('/research/attempts/3/take-back');
  expect(controller.takeBackResult).toEqual(result);
  expect(controller.data).toEqual(history);
  expect(changed).toHaveBeenCalledTimes(1);
});

it('finishes a write only after the read that replaced its own has answered', async () => {
  const taken = { ...page, attempts: [{ outcome: 'Taken back: you said this is another person' }] };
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

it('loads older attempts in steps of 20', async () => {
  const { controller, calls } = harness(Response.json({ ...page, attempts: Array(20).fill({}) }));
  await controller.setPerson(7);
  expect(controller.hasMore).toBe(true);
  await controller.showOlder();
  expect(calls[1].url).toContain('limit=40');
  expect(controller.hasMore).toBe(false);
});

it.each([
  { enrichment_enabled: false, providers: [] },
  { enrichment_enabled: true, providers: [] },
  { enrichment_enabled: true, providers: [{ ...provider, consent: false, notice: 'Needs consent' }] },
])('keeps history readable with setup state %o', async setup => {
  const history = { ...setup, attempts: [{ provider: 'Previous', outcome: 'Found' }] };
  const { controller } = harness(Response.json(history));
  await controller.setPerson(7);
  expect(controller.data).toEqual(history);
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
