import { duplicateArchive, savedPair } from '../components/people/duplicates.test-support';
import { candidate, requestOf } from './entity-fixtures.test-support';
import { describe, expect, it, vi } from 'vitest';

import { createAPIClient } from '../api/client';
import { DirectoryReviewController, IDENTITY_REVIEW_PAGE_LIMIT, type IdentityMatchCandidate } from './review-controller.svelte';
import { mergeResult, person } from './entity-fixtures.test-support';

function page(candidates: IdentityMatchCandidate[], offset = 0): Response {
  return Response.json({ candidates, limit: IDENTITY_REVIEW_PAGE_LIMIT, offset });
}

function deferredResponse() {
  let resolve!: (response: Response) => void;
  const promise = new Promise<Response>((next) => { resolve = next; });
  return { promise, resolve };
}

async function settle(controller: DirectoryReviewController, id: number, decision: 'accept' | 'reject', notes?: string) {
  if (notes !== undefined) controller.setDecisionDraft(id, notes);
  await controller.queueDecision(controller.rows.find(row => row.id === id)!, decision);
  return controller.settleDecision();
}

const saved = { ...candidate(17), left_kind: 'person', left_id: 7, right_kind: 'person', right_id: 9, blocker: 'person_merge_required', actionable: false };
const mergeRequired = () => Response.json({ error: 'person_merge_required' }, { status: 409 });

function profileResponse(path: string, revision?: number) {
  if (path.endsWith('/identities')) return Response.json({ identities: [] });
  if (!path.endsWith('/profile')) return;
  const id = Number(path.split('/').at(-2)), data = person(id, revision, []);
  return Response.json({ person: data }, { headers: { ETag: `"person-${id}-r${data.revision}"` } });
}

it.each([
  { status: 404, error: 'not_found', kind: 'stale' },
  { status: 503, error: 'identity_match_state_unavailable', kind: 'error' },
])('reloads the remaining pairs after a $status review response', async ({ status, error, kind }) => {
  const controller = new DirectoryReviewController(createAPIClient(async input => {
    const request = requestOf(input);
    if (request.method === 'POST') return Response.json({ error, message: 'Decision unavailable' }, { status });
    return profileResponse(new URL(request.url).pathname) ?? page([saved]);
  }));
  controller.rows = [candidate(16), saved];
  try {
    const result = await settle(controller, 16, 'reject');
    expect(result).toMatchObject({ status, kind });
    expect(controller.rows).toEqual([saved]);
    expect(controller.decisionError).toBe(status === 404 ? 'That pair changed, so your decision was not saved.' : 'Decision unavailable');
  } finally { controller.destroy(); }
});

describe('DirectoryReviewController', () => {
  it.each(['next', 'previous'])('opens the %s surviving neighbor when a merge removes the open pair', async direction => {
    const first = savedPair(10, 41, 42, 'very_likely');
    const ab = savedPair(11, 1, 2), ac = savedPair(12, 1, 3), bc = savedPair(13, 2, 3);
    const next = savedPair(14, 51, 52);
    const rows = direction === 'next' ? [first, ab, bc, next, ac] : [first, ac, ab, bc];
    const { controller, archive } = duplicateArchive({ rows });
    try {
      controller.setWide(true);
      await controller.loadIdentityPage();
      await controller.openPair(ab);
      await controller.queueDecision(ab, 'accept');
      expect(controller.selected?.id).toBe(bc.id);
      // Keeping A collapses B–C into the existing A–C pair.
      archive.rows = rows.filter(row => row.id !== bc.id);
      await controller.settleDecision();
      expect(controller.selected?.id).toBe(direction === 'next' ? next.id : ac.id);
    } finally { controller.destroy(); }
  });

  it.each(['next', 'history'])('keeps the refreshed pair open when %s navigation encounters a stale decision', async action => {
    const rows = Array.from({ length: 12 }, (_, i) => savedPair(i + 1, i * 2 + 1, i * 2 + 2));
    const controller = new DirectoryReviewController(createAPIClient(async input => {
      const request = requestOf(input), url = new URL(request.url);
      if (request.method === 'POST') {
        rows[0] = { ...rows[0]!, review_token: 'updated' };
        return Response.json({ error: 'identity_match_review_stale' }, { status: 409 });
      }
      const offset = Number(url.searchParams.get('offset'));
      return profileResponse(url.pathname) ?? page(rows.slice(offset), offset);
    }));
    try {
      controller.setWide(true);
      await controller.loadIdentityPage();
      await controller.queueDecision(rows[0]!, 'reject');
      expect(controller.selected?.id).toBe(2);
      if (action === 'next') await controller.loadNextPage();
      else await controller.setIdentityState('accepted');
      expect(controller.selected?.review_token).toBe('updated');
      expect(controller.identityState).toBe('candidate');
      expect(controller.offset).toBe(0);
      expect(controller.decisionError).toBe('That pair changed, so your decision was not saved.');
    } finally { controller.destroy(); }
  });

  it.each(['rejection', 'split'])('refuses a saved merge after a %s in another tab', async change => {
    const split = change === 'split';
    const row = split ? { ...candidate(17), blocker: 'person_merge_required', actionable: false,
      left_person: { person_id: 7, revision: 4 }, right_person: { person_id: 9, revision: 2 } } : saved;
    const writes: Request[] = [];
    let changed = false;
    const controller = new DirectoryReviewController(createAPIClient(async input => {
      const request = requestOf(input), path = new URL(request.url).pathname;
      if (request.method === 'POST') {
        writes.push(request);
        if (path.endsWith('/merge')) return Response.json(mergeResult(person(7, 6)));
        return Response.json({ error: 'identity_match_review_stale' }, { status: 409 });
      }
      if (path.includes('/participants/')) return Response.json({ identifiers: [] });
      return profileResponse(path, split && changed && path.includes('/7/') ? 5 : undefined)
        ?? page(!changed ? [row] : split ? [{ ...row, left_person: { person_id: 12, revision: 1 }, review_token: 'new' }] : []);
    }));
    try {
      await controller.loadIdentityPage();
      changed = split;
      await controller.openPair(controller.rows[0]);
      if (split) expect(controller.merge?.survivor.etag).toBe('"person-7-r5"');
      changed = true;
      const result = await settle(controller, 17, 'accept');
      expect(writes.map(r => new URL(r.url).pathname)).toEqual(['/api/v1/identity/match-candidates/17/review/accept']);
      expect(await writes[0]!.json()).toEqual({ review_token: row.review_token });
      expect(result).toMatchObject({ kind: 'stale' });
      expect(controller.rows.map(pair => pair.left_person?.person_id)).toEqual(split ? [12] : []);
    } finally { controller.destroy(); }
  });

  it('refreshes the open review even when the token is unchanged', async () => {
    const row = savedPair(17, 7, 9, 'likely');
    const updated = savedPair(17, 7, 9, 'check_carefully');
    const { controller } = duplicateArchive({ rows: [updated] });
    try {
      await controller.openPair(row);
      await controller.loadIdentityPage();
      controller.pressMerge();
      expect(controller.armed).toBe(true);
    } finally { controller.destroy(); }
  });

  it.each([true, false])('prioritizes open senders, opened before queue starts=%s', async early => {
    const rows = [1, 3, 5].map(id => ({ ...candidate(id), left_id: id, right_id: id + 1 }));
    const { controller, requests } = duplicateArchive({ rows });
    controller.rows = rows;
    try {
      if (early) await controller.openPair(rows[2]);
      controller.requestSummaries();
      if (!early) await controller.openPair(rows[2]);
      const expected = early ? [5, 6] : [1, 5, 6];
      await vi.waitFor(() => expect(requests.length).toBeGreaterThanOrEqual(expected.length));
      expect(requests.slice(0, expected.length).map(r => new URL(r.url).pathname))
        .toEqual(expected.map(id => `/api/v1/participants/${id}`));
    } finally { controller.destroy(); }
  });

  it('restores the chosen keeper on undo', async () => {
    const row = savedPair(17, 7, 9);
    const { controller, requests } = duplicateArchive({ rows: [row] });
    controller.rows = [row];
    try {
      await controller.openPair(row);
      controller.chooseKeeper(9);
      await controller.queueDecision(row, 'accept');
      controller.undoDecision();
      await controller.settleDecision();
      expect(requests.some(request => request.method === 'POST')).toBe(false);
      expect(controller.hidden.size).toBe(0);
      await vi.waitFor(() => expect(controller.merge?.survivor.person.id).toBe(9));
    } finally { controller.destroy(); }
  });

  it('checks the displayed token before merging saved people once with the displayed revisions', async () => {
    let newerRevision: number | undefined;
    const requests: Request[] = [];
    const controller = new DirectoryReviewController(createAPIClient(async input => {
      const request = requestOf(input);
      const profile = profileResponse(new URL(request.url).pathname, newerRevision);
      if (profile) return profile;
      requests.push(request);
      if (request.url.endsWith('/accept')) return mergeRequired();
      return request.method === 'POST' ? Response.json(mergeResult(person(7, 5))) : page([]);
    }));
    controller.rows = [saved];
    try {
      await controller.openPair(saved);
      newerRevision = 6;
      await controller.queueDecision(saved, 'accept');
      await controller.settleDecision();
      expect(requests.map(r => new URL(r.url).pathname)).toEqual(['/api/v1/identity/match-candidates/17/review/accept', '/api/v1/people/7/merge', '/api/v1/identity/match-candidates']);
      expect(await requests[0]!.json()).toEqual({ review_token: saved.review_token });
      expect(requests[1]!.headers.get('If-Match')).toBe('"person-7-r4", "person-9-r2"');
      expect(requests[1]!.keepalive).toBe(true);
      expect(controller.rows).toEqual([]);
    } finally { controller.destroy(); }
  });
  it('uses the generated list contract, aborts a superseded page, and discards its stale response', async () => {
    const first = deferredResponse();
    const requests: Request[] = [];
    const fetchFn = vi.fn<typeof fetch>(async (input) => {
      const request = requestOf(input);
      requests.push(request);
      if (requests.length === 1) return first.promise;
      return page([candidate(2, 'conflict')]);
    });
    const controller = new DirectoryReviewController(createAPIClient(fetchFn));

    const candidateLoad = controller.loadIdentityPage(0, 'candidate');
    await vi.waitFor(() => expect(requests).toHaveLength(1));
    const conflictLoad = controller.loadIdentityPage(0, 'conflict');
    await conflictLoad;

    expect(requests[0]!.signal.aborted).toBe(true);
    const query = new URL(requests[1]!.url).searchParams;
    expect(query.get('state')).toBe('candidate,conflict');
    expect(query.get('limit')).toBe('11');
    expect(query.get('offset')).toBe('0');
    expect(controller.rows).toEqual([candidate(2, 'conflict')]);

    first.resolve(page([candidate(1)]));
    await candidateLoad;
    expect(controller.rows).toEqual([candidate(2, 'conflict')]);
  });

  it.each(['next', 'previous'] as const)('retains the prior page after a %s-page failure', async direction => {
    const firstPage = Array.from({ length: IDENTITY_REVIEW_PAGE_LIMIT + 1 }, (_, index) => candidate(index + 1));
    const secondPage = [candidate(101)];
    const failedOffset = direction === 'next' ? '10' : '0';
    let failedAttempts = 0;
    const offsets: string[] = [];
    const fetchFn = vi.fn<typeof fetch>(async (input) => {
      const url = new URL(requestOf(input).url);
      if (url.pathname.includes('/participants/')) return Response.json({ id: Number(url.pathname.split('/').at(-1)), display_label: 'Synthetic person', identifiers: [], activity_count: 1 });
      const offset = url.searchParams.get('offset') ?? '';
      offsets.push(offset);
      if (offset === failedOffset && offsets.length > 1) {
        failedAttempts += 1;
        if (failedAttempts === 1) return Response.json({ error: 'unavailable', message: 'Queue unavailable' }, { status: 503 });
      }
      return offset === '0' ? page(firstPage) : page(secondPage, 10);
    });
    const controller = new DirectoryReviewController(createAPIClient(fetchFn));

    await controller.loadIdentityPage();
    expect(controller.hasNextPage).toBe(true);
    if (direction === 'previous') await controller.loadNextPage();
    await (direction === 'next' ? controller.loadNextPage() : controller.loadPreviousPage());
    expect(controller.rows).toEqual(direction === 'next' ? firstPage.slice(0, 10) : secondPage);
    expect(controller.offset).toBe(direction === 'next' ? 0 : 10);
    expect(controller.pageError).toBe('Queue unavailable');
    expect(controller.error).toBeNull();
    if (direction === 'previous') expect(offsets).toEqual(['0', '10', '0']);

    await controller.retryPage();
    expect(offsets).toEqual(direction === 'next' ? ['0', '10', '10'] : ['0', '10', '0', '0']);
    expect(controller.rows).toEqual(direction === 'next' ? secondPage : firstPage.slice(0, 10));
    expect(controller.offset).toBe(direction === 'next' ? 10 : 0);
    expect(controller.hasPreviousPage).toBe(direction === 'next');
    expect(controller.hasNextPage).toBe(direction === 'previous');
  });

  it('keeps the first unseen candidate when a queued decision removes a row before a forward retry', async () => {
    let candidates = Array.from({ length: 21 }, (_, index) => candidate(index + 1));
    const offsets: number[] = [];
    let failNextPage = true;
    const controller = new DirectoryReviewController(createAPIClient(async input => {
      const request = requestOf(input);
      const url = new URL(request.url);
      if (url.pathname.includes('/participants/')) return Response.json({
        id: Number(url.pathname.split('/').at(-1)), display_label: 'Synthetic person', identifiers: [], activity_count: 1
      });
      if (request.method === 'POST') {
        expect(url.pathname).toBe('/api/v1/identity/match-candidates/1/review/reject');
        candidates = candidates.filter(row => row.id !== 1);
        return Response.json({ candidate: candidate(1, 'rejected'), identity_revision: 1, cache_state: 'ready' });
      }
      const offset = Number(url.searchParams.get('offset'));
      offsets.push(offset);
      if (offset === 10 && failNextPage) {
        failNextPage = false;
        return Response.json({ message: 'Queue unavailable' }, { status: 503 });
      }
      const limit = Number(url.searchParams.get('limit'));
      return page(candidates.slice(offset, offset + limit), offset);
    }));
    try {
      await controller.loadIdentityPage();
      await controller.loadNextPage();
      expect(controller.pageError).toBe('Queue unavailable');
      await controller.queueDecision(controller.rows[0]!, 'reject');

      await controller.retryPage();

      expect(offsets).toEqual([0, 10, 0, 9]);
      expect(controller.rows.map(row => row.id)).toEqual([11, 12, 13, 14, 15, 16, 17, 18, 19, 20]);
      expect(controller.offset).toBe(9);
      expect(controller.pageError).toBeNull();
      expect(controller.hasNextPage).toBe(true);
      await controller.loadNextPage();
      expect(controller.rows.map(row => row.id)).toEqual([21]);
    } finally { controller.destroy(); }
  });

  it.each(['restoration', 'History'] as const)('resets the offset synchronously before a failed %s load', async entry => {
    const restored = deferredResponse();
    let restoredAttempts = 0;
    const offsets: string[] = [];
    const firstPage = Array.from({ length: IDENTITY_REVIEW_PAGE_LIMIT + 1 }, (_, index) => candidate(index + 1));
    const fetchFn = vi.fn<typeof fetch>(async (input) => {
      const request = requestOf(input);
      const offset = new URL(request.url).searchParams.get('offset') ?? '';
      offsets.push(offset);
      if (offset === '10') return page([candidate(101)], 10);
      if (offsets.length === 1) return page(firstPage);
      restoredAttempts += 1;
      if (restoredAttempts === 1) return restored.promise;
      return page([candidate(1, entry === 'History' ? 'accepted' : 'candidate')]);
    });
    const controller = new DirectoryReviewController(createAPIClient(fetchFn));
    await controller.loadIdentityPage();
    await controller.loadNextPage();
    expect(controller.offset).toBe(10);
    expect(controller.rows).toEqual([candidate(101)]);

    if (entry === 'restoration') controller.applyURLState({ identityState: 'candidate' }, true);
    else void controller.setIdentityState('accepted');

    expect(controller.identityState).toBe(entry === 'restoration' ? 'candidate' : 'accepted');
    expect(new URL(requestOf(fetchFn.mock.lastCall![0]).url).searchParams.get('state')).toBe(entry === 'restoration' ? 'candidate,conflict' : 'accepted,rejected');
    expect(controller.offset).toBe(0);
    expect(controller.rows).toEqual([]);
    expect(controller.loading).toBe(true);
    restored.resolve(Response.json({ error: 'unavailable', message: 'Restoration failed' }, { status: 503 }));
    await vi.waitFor(() => expect(controller.error).toBe('Restoration failed'));
    expect(controller.pageError).toBeNull();
    expect(controller.offset).toBe(0);
    expect(controller.rows).toEqual([]);

    await controller.retryPage();
    expect(offsets).toEqual(['0', '10', '0', '0']);
    expect(controller.rows).toEqual([candidate(1, entry === 'History' ? 'accepted' : 'candidate')]);
  });

  it('keeps the reject note while the decision is pending without retrying it', async () => {
    const pending = deferredResponse();
    const requests: Request[] = [];
    const failure = () => Response.json({ error: 'unavailable', message: 'Decision unavailable' }, { status: 503 });
    const controller = new DirectoryReviewController(createAPIClient(async input => {
      const request = requestOf(input);
      requests.push(request);
      if (request.method === 'GET') return page([candidate(17)]);
      return pending.promise;
    }));
    try {
      await controller.loadIdentityPage();
      const decision = settle(controller, 17, 'reject', 'Original note');
      await vi.waitFor(() => expect(controller.isDecisionPending(17)).toBe(true));
      controller.setDecisionDraft(17, 'Overwrite attempt');
      expect(controller.getDecisionDraft(17)).toBe('Original note');
      pending.resolve(failure());
      await expect(decision).resolves.toEqual({ ok: false, kind: 'error', status: 503, message: 'Decision unavailable' });
      expect(controller.decisionError).toBe('Decision unavailable');
      expect(controller.getDecisionDraft(17)).toBe('Original note');
      expect(controller.rows).toEqual([candidate(17)]);
      expect(requests.filter(request => request.method === 'POST')).toHaveLength(1);
    } finally { pending.resolve(failure()); controller.destroy(); }
  });

  it.each([true, false])('Next reaches the first unseen pair after a merge removes two rows, reload=%s', async reload => {
    const rows = [saved, { ...saved, id: 18, left_id: 11 }, ...Array.from({ length: 9 }, (_, i) => savedPair(19 + i, 30 + i, 50 + i))];
    let merged = false;
    const controller = new DirectoryReviewController(createAPIClient(async input => {
      const url = new URL(requestOf(input).url), offset = Number(url.searchParams.get('offset'));
      if (url.pathname.endsWith('/accept')) return mergeRequired();
      if (url.pathname.endsWith('/merge')) { merged = true; return Response.json(mergeResult(person(7, 5))); }
      if (merged && !offset && !reload) return Response.json({ message: 'Unavailable' }, { status: 503 });
      const remaining = merged ? rows.slice(reload ? 2 : 1) : rows;
      return profileResponse(url.pathname) ?? page(remaining.slice(offset), offset);
    }));
    try {
      await controller.loadIdentityPage();
      await controller.openPair(saved);
      controller.setWide(true);
      await controller.queueDecision(saved, 'accept');
      await controller.loadNextPage();
      expect(controller.selected?.id).toBe(27);
    } finally { controller.destroy(); }
  });

  it.each([404, 409])('reopens an outdated pair without retrying the merge (%i)', async status => {
    let writes = 0;
    const controller = new DirectoryReviewController(createAPIClient(async input => {
      const request = requestOf(input), path = new URL(request.url).pathname;
      if (path.endsWith('/accept')) return mergeRequired();
      if (request.method === 'POST') {
        writes++;
        return Response.json({ error: status === 409 ? 'person_merge_revision_conflict' : 'not_found' }, { status });
      }
      return profileResponse(path, writes ? 6 : 4) ?? page([{ ...saved, review_token: 'updated' }]);
    }));
    controller.rows = [saved];
    try {
      await controller.openPair(saved);
      controller.chooseKeeper(9);
      await controller.queueDecision(saved, 'accept');
      await controller.settleDecision();
      await vi.waitFor(() => expect(controller.merge?.survivor.etag).toBe('"person-9-r6"'));
      expect(controller.selected?.review_token).toBe('updated');
      expect(controller.decisionError).toBe('One of these people changed, so nothing was merged.');
      expect(writes).toBe(1);
    } finally { controller.destroy(); }
  });

  it.each([true, false])('does not queue B–C after A–B changes its token, refresh=%s', async refresh => {
    const next = { ...saved, id: 18, left_id: 9, right_id: 11 };
    const controller = new DirectoryReviewController(createAPIClient(async input => {
      const request = requestOf(input);
      if (request.url.endsWith('/accept')) return mergeRequired();
      if (request.method === 'POST') return Response.json(mergeResult(person(7, 5)));
      return profileResponse(new URL(request.url).pathname) ?? (refresh
        ? page([{ ...next, left_id: 7, review_token: 'changed' }])
        : Response.json({ message: 'Unavailable' }, { status: 503 }));
    }));
    controller.rows = [saved, next];
    try {
      await controller.openPair(saved);
      await controller.queueDecision(saved, 'accept');
      await vi.waitFor(() => expect(controller.canMerge).toBe(true));
      await controller.queueDecision(next, 'accept');
      expect(controller.pending).toBeUndefined();
      expect(controller.decisionError).toBe('That pair changed, so your decision was not saved.');
    } finally { controller.destroy(); }
  });

  it.each([[7, 11, 11], [9, 11, 11], [7, 9, 7]])('after keeping %i in A–B, restores the B–C choice %i if still present', async (keep, choice, expected) => {
    const first = { ...saved, review_token: 'first' }, next = { ...saved, id: 18, left_id: 9, right_id: 11, review_token: 'before' };
    const writes: Request[] = [];
    const controller = new DirectoryReviewController(createAPIClient(async input => {
      const request = requestOf(input), path = new URL(request.url).pathname;
      if (path.endsWith('/accept')) return mergeRequired();
      if (request.method === 'POST') { writes.push(request); return Response.json(mergeResult(person(keep, 5))); }
      return profileResponse(path, writes.length ? 6 : 4) ?? page(writes.length ? [{ ...next, left_id: keep, review_token: 'after' }] : [first, next]);
    }));
    try {
      await controller.loadIdentityPage();
      await controller.openPair(controller.rows[0]);
      controller.chooseKeeper(keep);
      await controller.queueDecision(controller.selected!, 'accept');
      expect(controller.selected?.id).toBe(18);
      await vi.waitFor(() => expect(controller.canMerge).toBe(true));
      controller.chooseKeeper(choice);
      controller.pressMerge();
      expect(controller.armed).toBe(true);
      await controller.settleDecision();
      await vi.waitFor(() => expect(controller.canMerge).toBe(true));
      // Keeping B changes the token and revisions even though both endpoints stay put.
      expect(controller.selected).toMatchObject({ left_id: keep, review_token: 'after' });
      expect(controller.armed).toBe(false);
      await settle(controller, 18, 'accept');
      expect(writes[1]?.headers.get('If-Match')).toBe(`"person-${expected}-r6", "person-${expected === keep ? 11 : keep}-r6"`);
    } finally { controller.destroy(); }
  });

  it('leaves the refreshed sender pair for a separate decision after merging profiles', async () => {
    const row = { ...candidate(17), blocker: 'person_merge_required', left_person: { person_id: 7, revision: 4 }, right_person: { person_id: 9, revision: 2 } };
    const accepts: unknown[] = [];
    const refreshed = { ...row, review_token: 'fresh', right_person: { person_id: 7, revision: 5 }, actionable: true, blocker: undefined };
    const controller = new DirectoryReviewController(createAPIClient(async input => {
      const request = requestOf(input), path = new URL(request.url).pathname;
      if (path.endsWith('/merge')) return Response.json(mergeResult(person(7, 5)));
      if (path.endsWith('/accept')) {
        accepts.push(await request.json());
        return mergeRequired();
      }
      return profileResponse(path) ?? page([refreshed]);
    }));
    controller.rows = [row];
    try {
      await controller.openPair(row);
      await controller.queueDecision(row, 'accept');
      const result = await controller.settleDecision();
      expect(accepts).toEqual([{ review_token: row.review_token }]);
      expect(result).toMatchObject({ ok: true, identityRevision: 8 });
      expect(controller.rows).toEqual([refreshed]);
      expect(controller.status).toBe('Profiles merged into Synthetic One. The pair you merged is back in the list: open it and choose Merge again to record the sender match.');
    } finally { controller.destroy(); }
  });

  it.each(['newer To review', '409 recovery', '503 failure remains available after History navigation'] as const)('preserves the active review context after deferred settlement: %s', async scenario => {
    const decisionResponse = deferredResponse();
    const conflict = {
      error: 'person_merge_required', message: 'Choose a survivor', profiles: [
        { etag: '"person-7-r4"', person: person(7) },
        { etag: '"person-9-r2"', person: person(9) }
      ]
    };
    const requests: Request[] = [];
    let reads = 0;
    const historyRows = [candidate(88, 'accepted')];
    const controller = new DirectoryReviewController(createAPIClient(async input => {
      const request = requestOf(input);
      requests.push(request);
      if (request.method === 'POST') return decisionResponse.promise;
      reads += 1;
      const params = new URL(request.url).searchParams;
      return params.get('state') === 'accepted,rejected' ? page(historyRows, Number(params.get('offset'))) : page([candidate(reads === 1 ? 17 : reads === 2 ? 99 : 100)]);
    }));
    try {
      await controller.loadIdentityPage();
      controller.setDecisionDraft(17, 'Review both profiles');
      await controller.queueDecision(controller.rows[0]!, 'accept');
      const navigation = scenario === 'newer To review' ? controller.setIdentityState('accepted') : undefined;
      const decision = controller.settleDecision();
      await vi.waitFor(() => expect(controller.isDecisionPending(17)).toBe(true));
      if (scenario === 'newer To review') {
        expect(controller.identityState).toBe('candidate');
        controller.applyURLState({ identityState: 'candidate' }, true);
        await vi.waitFor(() => expect(controller.rows).toEqual([candidate(99)]));
        decisionResponse.resolve(Response.json({ candidate: candidate(17, 'accepted'), identity_revision: 4, cache_state: 'ready' }));
        await expect(decision).resolves.toEqual({ ok: true, candidate: candidate(17, 'accepted'), cacheState: 'ready', identityRevision: 4 });
        await navigation;
        expect(controller.identityState).toBe('candidate');
        expect(controller.rows).toEqual([candidate(100)]);
        expect(controller.offset).toBe(0);
        expect(controller.pageError).toBeNull();
        expect(controller.status).toBeNull();
        expect(reads).toBe(3);
      } else {
        await controller.setIdentityState('accepted');
        await vi.waitFor(() => expect(controller.rows).toEqual(historyRows));
        if (scenario === '409 recovery') {
          decisionResponse.resolve(Response.json(conflict, { status: 409 }));
          await expect(decision).resolves.toMatchObject({ ok: false, kind: 'stale', status: 409 });
        }
        if (scenario === '503 failure remains available after History navigation') {
          decisionResponse.resolve(Response.json({ error: 'unavailable', message: 'Decision unavailable' }, { status: 503 }));
          await expect(decision).resolves.toMatchObject({ ok: false, kind: 'error', status: 503, message: 'Decision unavailable' });
          expect(controller.decisionError).toBe('Decision unavailable');
        } else {
          expect(controller.decisionError).toBe('That pair changed, so your decision was not saved.');
        }
        expect(controller.identityState).toBe('accepted');
        expect(controller.offset).toBe(0);
        expect(controller.rows).toEqual(historyRows);
      }
      expect(controller.isDecisionPending(17)).toBe(false);
      expect(requests.filter(request => request.method === 'POST')).toHaveLength(1);
    } finally { controller.destroy(); }
  });

  it('aborts the pending decision and clears its state when destroyed', async () => {
    const decisionRequest = deferredResponse();
    const requests: Request[] = [];
    const fetchFn = vi.fn<typeof fetch>(async (input) => {
      const request = requestOf(input);
      requests.push(request);
      if (request.method === 'GET') return page([candidate(17)]);
      return decisionRequest.promise;
    });
    const controller = new DirectoryReviewController(createAPIClient(fetchFn));

    await controller.loadIdentityPage();
    controller.setDecisionDraft(17, 'Ephemeral note');
    void settle(controller, 17, 'reject');
    await vi.waitFor(() => expect(requests).toHaveLength(2));
    controller.destroy();

    expect(requests[1]!.signal.aborted).toBe(true);
    expect(controller.pendingDecisions.size).toBe(0);
    expect(controller.getDecisionDraft(17)).toBe('');
    expect(controller.loading).toBe(false);
  });
});

it.each(['restoration', 'stale token'] as const)('refreshes evidence through %s', async reconciliation => {
  const writes: Request[] = [];
  let decided = false;
  const controller = new DirectoryReviewController(createAPIClient(async input => {
    const request = requestOf(input);
    if (request.method === 'POST') {
      writes.push(request);
      decided = true;
      return Response.json({ error: 'identity_match_review_stale', message: 'Changed' }, { status: 409 });
    }
    const path = new URL(request.url).pathname;
    if (path.includes('/participants/')) return Response.json({ id: Number(path.split('/').at(-1)), display_label: decided ? 'Updated Example' : 'Original Example', activity_count: decided ? 9 : 3, identifiers: [{ participant_id: Number(path.split('/').at(-1)), type: 'email', is_primary: true, value: decided ? 'updated@example.com' : 'original@example.com' }] });
    return page([{ ...candidate(1), review_token: decided ? 'fresh-token' : 'old-token' }]);
  }));
  try {
    await controller.loadIdentityPage();
    expect(controller.rows[0]?.review_token).toBe('old-token');
    controller.requestSummaries();
    await vi.waitFor(() => expect(controller.summaries.get('participant:10')).toMatchObject({ name: 'Original Example', address: 'original@example.com', count: 3 }));
    if (reconciliation === 'restoration') {
      decided = true;
      controller.applyURLState({ identityState: 'candidate' }, true);
    } else {
      await expect(settle(controller, 1, 'accept')).resolves.toMatchObject({ ok: false, kind: 'stale', status: 409 });
      expect(writes).toHaveLength(1);
      expect(controller.decisionError).toBe('That pair changed, so your decision was not saved.');
      expect(controller.pageError).toBeNull();
    }
    await vi.waitFor(() => expect(controller.rows[0]?.review_token).toBe('fresh-token'));
    controller.requestSummaries();
    await vi.waitFor(() => expect(controller.summaries.get('participant:10')).toMatchObject({ name: 'Updated Example', address: 'updated@example.com', count: 9 }));
  } finally { controller.destroy(); }
});

it.each([
  { decision: 'accept', reconciliation: 'ready' },
  { decision: 'reject', reconciliation: 'ready' },
  { decision: 'accept', reconciliation: 'pending' },
  { decision: 'accept', reconciliation: 'failed' }
] as const)('settles $decision through $reconciliation', async ({ decision, reconciliation }) => {
  const writes: Array<{ path: string; body: unknown; keepalive: boolean }> = [];
  const settled = vi.fn();
  const refresh = deferredResponse();
  const accepted = candidate(1, decision === 'accept' ? 'accepted' : 'rejected');
  const cacheState = 'ready';
  let decided = false;
  const controller = new DirectoryReviewController(createAPIClient(async input => {
    const request = requestOf(input);
    if (request.method === 'POST') {
      writes.push({ path: new URL(request.url).pathname, body: await request.json(), keepalive: request.keepalive });
      decided = true;
      return Response.json({ candidate: accepted, cache_state: cacheState, identity_revision: 4 });
    }
    const path = new URL(request.url).pathname;
    if (path.includes('/participants/')) return Response.json({ id: Number(path.split('/').at(-1)), display_label: decided ? 'Updated Example' : 'Original Example', activity_count: decided ? 9 : 3, identifiers: [{ participant_id: Number(path.split('/').at(-1)), type: 'email', is_primary: true, value: decided ? 'updated@example.com' : 'original@example.com' }] });
    if (decided && reconciliation === 'pending') return refresh.promise;
    if (decided && reconciliation === 'failed') return Response.json({ error: 'unavailable', message: 'Reload failed' }, { status: 503 });
    return page(decided ? [candidate(2)] : reconciliation === 'ready' ? [candidate(1), candidate(2)] : [candidate(1)]);
  }), undefined, settled);
  try {
    await controller.loadIdentityPage();
    const saved = { id: 7, name: 'Saved', address: 'Saved person', lastAt: null };
    controller.summaries.set('participant:999', saved);
    const completion = settle(controller, 1, decision, '  Different people  ');
    if (reconciliation === 'pending') {
      await vi.waitFor(() => expect(controller.rows).toEqual([]));
      expect(controller.isDecisionPending(1)).toBe(true);
      refresh.resolve(page([candidate(2)]));
    }
    await expect(completion).resolves.toEqual({ ok: true, candidate: accepted, cacheState, identityRevision: 4 });
    await vi.waitFor(() => expect(settled).toHaveBeenCalledOnce());
    expect(controller.isDecisionPending(1)).toBe(false);
    expect(writes).toEqual([{ path: `/api/v1/identity/match-candidates/1/review/${decision}`, body: { review_token: 'token-1-candidate', notes: 'Different people' }, keepalive: true }]);
    expect(controller.rows).toEqual(reconciliation === 'failed' ? [] : [candidate(2)]);
    expect(controller.getDecisionDraft(1)).toBe('');
    expect(controller.summaries.has('participant:999')).toBe(decision === 'reject');
    if (reconciliation === 'pending') expect(controller.status).toBe('Merged.');
    if (reconciliation === 'failed') {
      expect(controller.error).toBe('Reload failed');
      expect(controller.decisionError).toBeNull();
    }
  } finally { controller.destroy(); }
});

it('returns to the first page when deciding the last later-page row empties that offset', async () => {
  let decided = false;
  const controller = new DirectoryReviewController(createAPIClient(async input => {
    const request = requestOf(input);
    if (request.method === 'POST') { decided = true; return Response.json({ candidate: candidate(11, 'rejected'), identity_revision: 1, cache_state: 'ready' }); }
    const offset = Number(new URL(request.url).searchParams.get('offset'));
    return page(offset ? decided ? [] : [candidate(11)] : Array.from({ length: decided ? 10 : 11 }, (_, i) => candidate(i + 1)), offset);
  }));
  try {
    await controller.loadIdentityPage();
    await controller.loadNextPage();
    await settle(controller, 11, 'reject');
    expect(controller.offset).toBe(0);
    expect(controller.rows).toHaveLength(10);
    expect(controller.hasNextPage).toBe(false);
  } finally { controller.destroy(); }
});

it.each([
  { direction: 'next', failed: false },
  { direction: 'retry', failed: false },
  { direction: 'invalidate', failed: false },
  { direction: 'next', failed: true },
] as const)('settles its queued decision before $direction navigation, failed=$failed', async ({ direction, failed }) => {
  const decision = deferredResponse(), destination = deferredResponse();
  const target = direction === 'invalidate' ? 0 : failed ? 10 : 9;
  const order: string[] = [];
  let reads = 0;
  let moving = false, decided = false, posted = false, destinationRead = false;
  const rows = Array.from({ length: 11 }, (_, index) => candidate(index + 1));
  const controller = new DirectoryReviewController(createAPIClient(async input => {
    const request = requestOf(input);
    order.push(request.method);
    if (request.method === 'POST') { posted = true; const response = await decision.promise; decided = !failed; order.push('POST resolved'); return response; }
    if (direction === 'invalidate') return page([candidate(++reads)]);
    const offset = Number(new URL(request.url).searchParams.get('offset'));
    if (!moving && offset === 10 && direction === 'retry') return Response.json({ message: 'Queue unavailable' }, { status: 503 });
    if (moving && offset === target) { destinationRead = true; return destination.promise; }
    return page(decided ? rows.slice(1) : rows, offset);
  }));
  try {
    await controller.loadIdentityPage(0);
    if (direction === 'retry') await controller.loadNextPage();
    await controller.queueDecision(controller.rows[0]!, 'reject');
    moving = true;
    const navigation = direction === 'next' ? controller.loadNextPage() : direction === 'invalidate' ? controller.invalidate(true) : controller.retryPage();
    await vi.waitFor(() => expect(posted).toBe(true));
    if (direction === 'invalidate') expect(order).toEqual(['GET', 'POST']);
    decision.resolve(failed ? Response.json({ message: 'Decision unavailable' }, { status: 503 }) : Response.json({ candidate: candidate(1, 'rejected'), identity_revision: 1, cache_state: 'ready' }));
    await vi.waitFor(() => expect(controller.pendingDecisions.size).toBe(0));
    if (direction !== 'invalidate') {
      await vi.waitFor(() => expect(destinationRead).toBe(true));
      destination.resolve(page([candidate(failed ? 11 : 101)], target));
    }
    await navigation;
    expect(controller.offset).toBe(target);
    expect(controller.rows.map(row => row.id)).toEqual([direction === 'invalidate' ? 3 : failed ? 11 : 101]);
    if (direction === 'invalidate') {
      expect(order).toEqual(['GET', 'POST', 'POST resolved', 'GET', 'GET']);
      expect(controller.hidden.has(1)).toBe(false);
    }
    if (failed) {
      expect(controller.hidden.size).toBe(0);
      expect(controller.decisionError).toBe('Decision unavailable');
    }
    if (direction === 'next' && !failed) {
      await controller.loadPreviousPage();
      expect(controller.offset).toBe(0);
      expect(controller.rows.map(row => row.id)).toEqual([2, 3, 4, 5, 6, 7, 8, 9, 10, 11]);
    }
  } finally { controller.destroy(); }
});
