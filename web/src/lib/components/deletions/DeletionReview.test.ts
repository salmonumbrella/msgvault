import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import type { ExploreSelection } from '../../api/generated/models';
import DeletionReview from './DeletionReview.svelte';

const selection: ExploreSelection = {
  mode: 'explicit', predicate: { presentation: 'table' }, row_keys: ['source:1:message:m1'],
  cache_revision: 'cache-1', search_provenance: {}
};

function preflight(overrides: Record<string, unknown> = {}) {
  return {
    count: 3, deletable_count: 2, estimated_bytes: 3 * 1024, cache_revision: 'cache-1', search_provenance: {},
    unavailable_actions: [], operation_token: 'token-1', expires_at: '2026-07-19T10:05:00Z', ...overrides
  };
}

function api(review = preflight(), paths: string[] = []) {
  return createAPIClient(vi.fn<typeof fetch>(async (input) => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    paths.push(path);
    if (path.endsWith('/explore/preflight')) return Response.json(review);
    return Response.json({}, { status: 404 });
  }));
}

function preview(account = 'archive@example.com') {
  return {
    dry_run: true, message_count: 2, matched_count: 3, skipped_count: 1, account,
    summary: {
      message_count: 2, total_size_bytes: 2 * 1024, date_range: ['2019-03-02', '2024-11-30'], accounts: [account],
      top_senders: [{ sender: 'news@example.com', count: 2 }],
      sample_subjects: ['Weekly offers', '<b>Your receipt</b>']
    }
  };
}

async function stageWhenReady(): Promise<void> {
  const button = await screen.findByRole<HTMLButtonElement>('button', { name: 'Stage 2 messages' });
  await waitFor(() => expect(button.disabled).toBe(false));
  await fireEvent.click(button);
}

afterEach(() => {
  document.body.replaceChildren();
});

it('names the accounts and blocks staging when eligible mail spans accounts', async () => {
  const review = preflight({
    unavailable_actions: [{ action: 'stage_deletion', reason: 'multi_account_selection:work-mail@example.test (gmail), home_mail@example.test (msmail)' }]
  });
  const paths: string[] = [];
  render(DeletionReview, { client: api(review, paths), selection, onclose: vi.fn() });
  expect(await screen.findByText('You can stage mail from only one account at a time. This selection has mail from work-mail@example.test (Gmail), home_mail@example.test (Microsoft mail).')).toBeDefined();
  expect(screen.getByText('3 messages matched · 3 KB')).toBeDefined();
  expect((screen.getByRole('button', { name: 'Stage 2 messages' }) as HTMLButtonElement).disabled).toBe(true);
  expect(paths).toEqual([expect.stringMatching(/\/explore\/preflight$/)]);
});

it('disables staging and says why when nothing qualifies', async () => {
  const review = preflight({
    deletable_count: 0,
    unavailable_actions: [{ action: 'stage_deletion', reason: 'selection_contains_items_that_cannot_be_deleted_from_source' }]
  });
  const paths: string[] = [];
  render(DeletionReview, { client: api(review, paths), selection, onclose: vi.fn() });
  expect(await screen.findByText('None of the selected items can be deleted from their source.')).toBeDefined();
  expect(await screen.findByText(/msgvault deletion purge/)).toBeDefined();
  const stage = await screen.findByRole('button', { name: 'Stage 0 messages' });
  expect((stage as HTMLButtonElement).disabled).toBe(true);
  expect(screen.queryByText('Checking…')).toBeNull();
  expect(paths).toEqual([expect.stringMatching(/\/explore\/preflight$/)]);
});

it('shows the summary without a click and holds Stage until it arrives', async () => {
  let finish: ((response: Response) => void) | undefined;
  const client = createAPIClient(async input => (input as Request).url.endsWith('/preflight')
    ? Response.json(preflight())
    : new Promise<Response>(resolve => { finish = resolve; }));
  render(DeletionReview, { client, selection, onclose: vi.fn() });
  await waitFor(() => expect(finish).toBeTypeOf('function'));
  expect(screen.getByText('3 messages matched')).toBeDefined();
  expect(screen.getByText('Checking…')).toBeDefined();
  const stage = screen.getByRole<HTMLButtonElement>('button', { name: 'Stage 2 messages' });
  expect(stage.disabled).toBe(true);
  finish!(Response.json(preview()));
  expect((await screen.findByRole('list', { name: 'Top senders by messages' })).textContent).toContain('news@example.com');
  const subjects = screen.getByRole('list', { name: 'Sample subjects' });
  expect(Array.from(subjects.children, item => item.textContent)).toEqual(['Weekly offers', '<b>Your receipt</b>']);
  expect(screen.getByText('archive@example.com')).toBeDefined();
  expect(screen.getByText('2 KB · 2019-03-02 to 2024-11-30')).toBeDefined();
  expect(screen.queryByText('Checking…')).toBeNull();
  expect(stage.disabled).toBe(false);
});

it('blocks staging after a failed preview until Try again succeeds', async () => {
  let previews = 0;
  const client = createAPIClient(async input => {
    if ((input as Request).url.endsWith('/preflight')) return Response.json(preflight());
    return ++previews === 1
      ? Response.json({ message: 'Selection spans several accounts' }, { status: 400 })
      : Response.json(preview());
  });
  render(DeletionReview, { client, selection, onclose: vi.fn() });
  await screen.findByText('Selection spans several accounts');
  expect(screen.getByText('2 eligible · 1 skipped')).toBeDefined();
  expect(screen.queryByText('Checking…')).toBeNull();
  expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Stage 2 messages' }).disabled).toBe(true);
  await fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
  expect(await screen.findByText('news@example.com')).toBeDefined();
  expect(screen.queryByRole('alert')).toBeNull();
  expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Stage 2 messages' }).disabled).toBe(false);
});

it('keeps all-matching exclusions and its token through failed review load and failed staging', async () => {
  const matching: ExploreSelection = { ...selection, mode: 'all_matching', row_keys: undefined, exclusions: ['message:2'], predicate: { query: 'budget', search_mode: 'semantic', presentation: 'table' }, candidate_snapshot_id: 'snapshot-1' };
  const posts: unknown[] = [];
  let failStage = true, reads = 0;
  const client = createAPIClient(async input => {
    const request = input as Request, body = await request.clone().json();
    if (request.url.endsWith('/preflight')) return ++reads === 1 ? Response.json({ message: 'Unavailable' }, { status: 500 }) : Response.json(preflight({ search_deletion_scope: 'active', operation_token: `token-${reads}` }));
    posts.push(body);
    if (body.dry_run) return Response.json(preview('outlook@example.com'));
    if (failStage) { failStage = false; return Response.json({ message: 'Review expired' }, { status: 409 }); }
    return Response.json({ id: 'm365-batch', dry_run: false, message_count: 2, skipped_count: 1 }, { status: 201 });
  });
  const onStaged = vi.fn();
  render(DeletionReview, { client, selection: matching, onclose: vi.fn(), onStaged });
  await fireEvent.click(await screen.findByRole('button', { name: 'Try again' }));
  await screen.findByText('2 eligible · 1 skipped');
  await stageWhenReady();
  await screen.findByText('Review expired');
  expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Stage 2 messages' }).disabled).toBe(true);
  expect(screen.queryByText('outlook@example.com')).toBeNull();
  expect(screen.queryByText('news@example.com')).toBeNull();
  expect(onStaged).not.toHaveBeenCalled();
  await fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
  await stageWhenReady();
  await screen.findByText('m365-batch');
  expect(posts).toEqual([
    { selection: matching, operation_token: 'token-2', dry_run: true },
    { selection: matching, operation_token: 'token-2', dry_run: false, description: 'reviewed matching selection' },
    { selection: matching, operation_token: 'token-3', dry_run: true },
    { selection: matching, operation_token: 'token-3', dry_run: false, description: 'reviewed matching selection' },
  ]);
});

it('handles a pending stage when the review stays mounted', async () => {
  let finish!: (response: Response) => void;
  const onclose = vi.fn(), onStaged = vi.fn();
  const client = createAPIClient(async input => {
    const request = input as Request;
    if (request.url.endsWith('/preflight')) return Response.json(preflight());
    if ((await request.clone().json()).dry_run) return Response.json(preview());
    return new Promise<Response>(resolve => { finish = resolve; });
  });
  render(DeletionReview, { client, selection, onclose, onStaged });
  await stageWhenReady();
  await waitFor(() => expect(finish).toBeTypeOf('function'));
  expect(screen.getByText('news@example.com')).toBeDefined();
  expect((screen.getByRole('button', { name: 'Cancel' }) as HTMLButtonElement).disabled).toBe(true);
  await fireEvent.keyDown(document, { key: 'Escape' });
  expect(onclose).not.toHaveBeenCalled();
  finish(Response.json({ id: 'batch-pending', message_count: 2, matched_count: 3, dry_run: false }, { status: 201 }));
  await screen.findByText('batch-pending');
  expect(onStaged).toHaveBeenCalledExactlyOnceWith('batch-pending');
  expect(screen.getByText('Staged: Matched: 3 · Staged: 2 · Skipped: 1')).toBeDefined();
  expect(screen.queryByRole('button', { name: 'Cancel' })).toBeNull();
  await fireEvent.click(screen.getByRole('button', { name: 'Done' }));
  expect(onclose).toHaveBeenCalledOnce();
});

it('aborts a pending stage after the review unmounts', async () => {
  let staging: Promise<Response> | undefined;
  const onStaged = vi.fn();
  const client = createAPIClient(async input => {
    const request = input as Request;
    if (request.url.endsWith('/preflight')) return Response.json(preflight());
    if ((await request.clone().json()).dry_run) return Response.json(preview());
    staging = new Promise<Response>((_resolve, reject) => {
      request.signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true });
    });
    return staging;
  });
  const view = render(DeletionReview, { client, selection, onclose: vi.fn(), onStaged });
  await stageWhenReady();
  await waitFor(() => expect(staging).toBeDefined());
  const aborted = expect(staging).rejects.toMatchObject({ name: 'AbortError' });
  view.unmount();
  await aborted;
  expect(onStaged).not.toHaveBeenCalled();
});
