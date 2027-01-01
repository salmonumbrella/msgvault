import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import type { PersonMergeSummary } from '../../api/generated/models';
import { mergeResult, person } from '../../directory/entity-fixtures.test-support';
import { addressFixture } from '../../directory/merge-fixtures.test-support';
import MergeHistoryList from './MergeHistoryList.svelte';

beforeEach(() => { vi.setSystemTime(new Date(2026, 11, 3, 12)); });
afterEach(() => { cleanup(); vi.useRealTimers(); });

function summary(id: number, absorbed: string, survivor: string, at: Date, current: number | null = 12): PersonMergeSummary {
  const participant = id * 100;
  return {
    merge: { ...mergeResult(person(12)).merge, id, absorbed_person_id: id + 1000, survivor_person_id: 12, current_person_id: current ?? undefined, actor: 'user', created_at: at.toISOString() },
    labels: {
      profiles: [{ id: 12, display_name: survivor, participant_ids: [] }, { id: id + 1000, display_name: absorbed, participant_ids: [participant] }],
      participants: [{ merge_id: id, participant_id: participant, origin_side: 'absorbed' }] as PersonMergeSummary['labels']['participants'],
      participant_ids: [participant], addresses: [addressFixture(participant, 'email', `merge${id}@example.com`)],
      absorbed_address_count: 1, incomplete: false,
    },
    participant_count: 1, pending_candidate_count: 0, row_action_counts: {}, row_count: 1, split_count: current ? 0 : 1,
  };
}

function renderList(respond: (path: string, request: Request) => Response | undefined) {
  const requests: Request[] = [];
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    requests.push(request);
    const response = respond(new URL(request.url).pathname, request);
    if (response) return response;
    throw new Error(`Unexpected request: ${request.url}`);
  });
  const onSplitCommitted = vi.fn(), onOpenPerson = vi.fn();
  render(MergeHistoryList, { client, onSplitCommitted, onOpenPerson });
  const lists = () => requests.filter(request => new URL(request.url).pathname === '/api/v1/person-merges');
  return { requests, lists, onSplitCommitted };
}

it('offers no Back on a merge opened from the list, and never loads the person\'s own list', async () => {
  // Merged into a person who has since been deleted, so their own list can't load.
  const merge = summary(2, 'C. Example', 'Cy Example', new Date(2026, 9, 1, 9), null);
  const { requests } = renderList(path => {
    if (path === '/api/v1/person-merges') return Response.json({ merges: [merge], limit: 51, offset: 0 });
    if (path === '/api/v1/person-merges/2') return Response.json({ merge: merge.merge, participants: merge.labels.participants, rows: [], splits: [], review_candidates: [], labels: { ...merge.labels, participants: undefined } });
    return Response.json({ error: 'person_profile_not_found' }, { status: 404 });
  });
  await fireEvent.click(await screen.findByRole('button', { name: /^Open C\. Example merged into Cy Example · / }));
  const dialog = within(await screen.findByRole('dialog', { name: 'C. Example merged into Cy Example' }));
  expect(dialog.queryByRole('button', { name: 'Back to History' })).toBeNull();
  expect(requests.map(request => new URL(request.url).pathname)).not.toContain('/api/v1/people/12/merges');
});

it('names an unnamed survivor by its number in the dialog, as its row does', async () => {
  const merge = summary(4, 'A. Example', '', new Date(2026, 11, 3, 9));
  renderList(path => {
    if (path === '/api/v1/person-merges') return Response.json({ merges: [merge], limit: 51, offset: 0 });
    if (path === '/api/v1/person-merges/4') return Response.json({ merge: merge.merge, participants: merge.labels.participants, rows: [], splits: [], review_candidates: [], labels: { ...merge.labels, participants: undefined } });
    if (path === '/api/v1/people/12') return Response.json(person(12, 4, [400], ''), { headers: { ETag: '"person-12-r4"' } });
    return undefined;
  });
  await fireEvent.click(await screen.findByRole('button', { name: /^Open A\. Example merged into Person 12 · / }));
  const dialog = within(await screen.findByRole('dialog', { name: 'A. Example merged into Person 12' }));
  expect(await dialog.findByRole('region', { name: 'Person 12' })).toBeDefined();
  await fireEvent.click(dialog.getByRole('button', { name: 'Split…' }));
  expect(await screen.findByRole('region', { name: 'Stays with Person 12' })).toBeDefined();
  // Back still leaves the split step for the merge it came from.
  await fireEvent.click(screen.getByRole('button', { name: 'Back to A. Example merged into Person 12' }));
  expect(await screen.findByRole('button', { name: 'Split…' })).toBeDefined();
  expect(screen.queryByRole('button', { name: /^Back to / })).toBeNull();
});

it('groups merges by day, opens one at its merge, and reloads the list after a split', async () => {
  const first = summary(4, 'A. Example', 'Ada Example', new Date(2026, 11, 3, 9));
  const splitBack = summary(2, 'C. Example', 'Cy Example', new Date(2026, 9, 1, 9), null);
  let merges = [
    first,
    summary(3, 'B. Example', 'Bo Example', new Date(2026, 11, 2, 9)),
    splitBack,
    summary(1, 'D. Example', 'Di Example', new Date(2026, 9, 1, 8)),
  ];
  const survivor = person(12, 4, [400], 'Ada Example');
  const detail = { merge: first.merge, participants: first.labels.participants, rows: [], splits: [], review_candidates: [], labels: { ...first.labels, participants: undefined } };
  const splitBackDetail = {
    merge: splitBack.merge, participants: splitBack.labels.participants!.map(participant => ({ ...participant, split_id: 54 })), rows: [], review_candidates: [], labels: { ...splitBack.labels, participants: undefined },
    splits: [{ id: 54, merge_id: 2, source_person_id: 12, new_person_id: 1002, new_person_uid: 'example-1002', source_revision_before: 4, source_revision_after: 5, exact_reversal: true, actor: 'user', created_at: splitBack.merge.created_at }],
  };
  const { lists, onSplitCommitted } = renderList((path, request) => {
    if (path === '/api/v1/person-merges/2') return Response.json(splitBackDetail);
    if (path === '/api/v1/person-merges') return Response.json({ merges, limit: 51, offset: 0 });
    if (path === '/api/v1/person-merges/4') return Response.json(detail);
    // The person's own list need not hold this merge on its first page.
    if (path === '/api/v1/people/12/merges') return Response.json({ merges: [], limit: 101, offset: 0 });
    if (path === '/api/v1/people/12') return Response.json(survivor, { headers: { ETag: '"person-12-r4"' } });
    if (path === '/api/v1/people/12/split' && request.method === 'POST') {
      // As the server does: a merge split back in full stays listed, with nobody left to split.
      merges = [{ ...first, merge: { ...first.merge, current_person_id: undefined }, split_count: 1 }, ...merges.slice(1)];
      return Response.json({
        exact_reversal: true, cache_state: 'ready', identity_revision: 2, source_person: person(12, 5, [], 'Ada Example'), new_person: person(19, 1, [400], 'A. Example'),
        split: { id: 55, merge_id: 4, source_person_id: 12, new_person_id: 19, new_person_uid: 'example-19', source_revision_before: 4, source_revision_after: 5, exact_reversal: true, actor: 'user', created_at: first.merge.created_at },
      });
    }
    return undefined;
  });

  await screen.findByText('A. Example merged into Ada Example');
  expect(screen.getAllByRole('heading', { level: 3 }).map(heading => heading.textContent)).toEqual(['Today', 'Yesterday', 'Older']);
  expect(within(screen.getByRole('region', { name: 'Older' })).getAllByText(/ merged into /).map(row => row.firstChild?.textContent?.trim())).toEqual(['C. Example merged into Cy Example', 'D. Example merged into Di Example']);
  expect(screen.queryByRole('navigation', { name: 'Merge history pages' })).toBeNull();

  // Split back in full: the row says so and still opens its detail.
  const row = (name: string) => screen.getByRole('button', { name: new RegExp(`^Open ${name} merged into `) }).closest('.detail-row')!.textContent;
  expect(row('C\\. Example')).toContain('nothing left to split');
  expect(row('A\\. Example')).not.toContain('nothing left to split');
  await fireEvent.click(screen.getByRole('button', { name: /^Open C\. Example merged into Cy Example · / }));
  const past = within(await screen.findByRole('dialog', { name: 'C. Example merged into Cy Example' }));
  await fireEvent.click(past.getByRole('button', { name: 'Close' }));
  await waitFor(() => expect(lists()).toHaveLength(2));

  await fireEvent.click(screen.getByRole('button', { name: /^Open A\. Example merged into Ada Example · / }));
  const dialog = within(await screen.findByRole('dialog', { name: 'A. Example merged into Ada Example' }));
  await fireEvent.click(await dialog.findByRole('button', { name: 'Split…' }));
  await fireEvent.click(await screen.findByRole('checkbox', { name: 'merge4@example.com' }));
  await fireEvent.click(screen.getByRole('button', { name: 'Split into new person' }));
  await waitFor(() => expect(onSplitCommitted).toHaveBeenCalledWith({ sourcePersonID: 12, newPersonID: 19 }));
  expect(lists()).toHaveLength(2);
  await fireEvent.click(await screen.findByRole('button', { name: 'Done' }));

  await waitFor(() => expect(row('A\\. Example')).toContain('nothing left to split'));
  expect(screen.queryByRole('dialog')).toBeNull();
  expect(screen.getByText('B. Example merged into Bo Example')).toBeDefined();
});

it('offers Retry after a failure, then says there are no merges', async () => {
  let fail = true;
  renderList(() => fail ? Response.json({ error: 'unavailable', message: 'Archive busy' }, { status: 503 }) : Response.json({ merges: [], limit: 51, offset: 0 }));
  const retry = await screen.findByRole('button', { name: 'Retry' });
  expect(screen.getByText("Couldn't load merge history.")).toBeDefined();
  expect(screen.queryByText('No merges yet')).toBeNull();
  fail = false;
  await fireEvent.click(retry);
  expect(await screen.findByText('No merges yet')).toBeDefined();
  expect(screen.queryByText("Couldn't load merge history.")).toBeNull();
});

it('pages through more than fifty merges', async () => {
  const all = Array.from({ length: 51 }, (_, index) => summary(51 - index, `Merged ${51 - index}`, 'Ada Example', new Date(2026, 8, 1)));
  const { lists } = renderList((_, request) => {
    const offset = Number(new URL(request.url).searchParams.get('offset'));
    return Response.json({ merges: all.slice(offset, offset + 51), limit: 51, offset });
  });
  await screen.findByText('Merged 51 merged into Ada Example');
  expect(screen.queryByText('Merged 1 merged into Ada Example')).toBeNull();
  await fireEvent.click(screen.getByRole('button', { name: 'Next page' }));
  expect(await screen.findByText('Merged 1 merged into Ada Example')).toBeDefined();
  expect(screen.queryByText('Merged 51 merged into Ada Example')).toBeNull();
  expect(new URL(lists().at(-1)!.url).search).toBe('?limit=51&offset=50');
});
