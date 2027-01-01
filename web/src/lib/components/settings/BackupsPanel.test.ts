import { fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';

import BackupsPanel from './BackupsPanel.svelte';
import { createAPIClient } from '../../api/client';
import type { BackupStatusResponse } from '../../api/generated/models';

const snapshot = {
  snapshot_id: 'S1',
  created_at: '2026-01-02T03:00:00Z',
  messages: 10,
  bytes_added: 2048,
  tag: 'scheduled',
  check: 'checked' as const,
};
const status: BackupStatusResponse = {
  repo: '/backups',
  schedule: '0 3 * * *',
  keep: 7,
  state: 'on_time',
  next_run: '2026-01-03T03:00:00Z',
  snapshots: [snapshot],
};

/** Answers each read with the next status, repeating the last. `down` fails that read. */
function mount(
  statuses: (Partial<BackupStatusResponse> | 'down')[],
  start = () => Response.json({ disposition: 'started' }, { status: 202 }),
) {
  const requests: string[] = [];
  let reads = 0;
  const client = createAPIClient(
    vi.fn<typeof fetch>(async (input) => {
      const request = input as Request;
      requests.push(`${request.method} ${new URL(request.url).pathname}`);
      if (request.method === 'POST') return start();
      const next = statuses[Math.min(reads++, statuses.length - 1)];
      if (next === 'down') throw new TypeError('Failed to fetch');
      return Response.json({ ...status, ...next });
    }),
  );
  return { requests, ...render(BackupsPanel, { client }) };
}

const button = () => screen.queryByRole('button', { name: 'Back up now' }) as HTMLButtonElement | null;
const reads = (requests: string[]) => requests.filter((request) => request === 'GET /api/v1/backups').length;

describe('BackupsPanel', () => {
  afterEach(() => vi.useRealTimers());

  it('lists the snapshots with their check and says what keep removes', async () => {
    mount([{}]);

    expect(await screen.findByText('Checked')).toBeDefined();
    expect(screen.getByText('On time')).toBeDefined();
    expect(screen.getByText('2 KB')).toBeDefined();
    expect(
      screen.getByText('Keeps the newest 7, plus any needed to restore them. Removes other snapshots, including ones you took yourself.'),
    ).toBeDefined();
  });

  it('starts a backup and asks again only while it runs', async () => {
    vi.useFakeTimers();
    const { requests } = mount([{}, { state: 'running' }, { state: 'running' }, {}]);
    await vi.advanceTimersByTimeAsync(20_000);
    expect(reads(requests)).toBe(1);

    await fireEvent.click(button()!);
    await vi.advanceTimersByTimeAsync(0);
    expect(requests).toContain('POST /api/v1/backups/run');
    expect(screen.getByText('Running')).toBeDefined();
    expect(button()!.getAttribute('aria-disabled') ?? String(button()!.disabled)).toBe('true');

    await vi.advanceTimersByTimeAsync(10_000);
    expect(reads(requests)).toBe(4);
    expect(screen.queryByText('Running')).toBeNull();
    await vi.advanceTimersByTimeAsync(20_000);
    expect(reads(requests)).toBe(4);
  });

  it('keeps asking and holds Back up now after a read during a backup fails', async () => {
    vi.useFakeTimers();
    const failed = { state: 'running' as const, error: 'listing snapshots: gone', snapshots: [] };
    const { requests } = mount([{ state: 'running' }, failed, { state: 'running' }]);
    await vi.advanceTimersByTimeAsync(5_000);

    expect(screen.getByText("Can't read the backup status.")).toBeDefined();
    expect(screen.getByText('listing snapshots: gone')).toBeDefined();
    expect(screen.queryByText(/No snapshots yet/)).toBeNull();
    expect(button()!.getAttribute('aria-disabled') ?? String(button()!.disabled)).toBe('true');

    await vi.advanceTimersByTimeAsync(5_000);
    expect(reads(requests)).toBe(3);
  });

  it('stops asking when it leaves the page', async () => {
    vi.useFakeTimers();
    const { requests, unmount } = mount([{ state: 'running' }]);
    await vi.advanceTimersByTimeAsync(5_000);
    expect(reads(requests)).toBe(2);

    unmount();
    await vi.advanceTimersByTimeAsync(20_000);
    expect(reads(requests)).toBe(2);
  });

  it('says why a backup did not start', async () => {
    mount([{}], () => Response.json({ error: 'backup_unavailable', message: 'scheduler stopped' }, { status: 503 }));
    await screen.findByText('Checked');

    await fireEvent.click(button()!);

    expect(await screen.findByText("Couldn't start a backup.")).toBeDefined();
    expect(screen.getByText('scheduler stopped')).toBeDefined();
  });

  it('reads the status instead of calling a start that got no answer failed', async () => {
    const { requests } = mount([{}, { state: 'running' }], () => {
      throw new TypeError('Failed to fetch');
    });
    await screen.findByText('Checked');

    await fireEvent.click(button()!);

    expect(await screen.findByText('Running')).toBeDefined();
    expect(reads(requests)).toBe(2);
    expect(screen.queryByText("Couldn't start a backup.")).toBeNull();
  });

  it('explains how to start when no folder is in use', async () => {
    mount([{ state: 'none', repo: '', schedule: '', snapshots: [] }]);

    expect(await screen.findByText(/No backup folder is set/)).toBeDefined();
    expect(button()).toBeNull();
    expect(screen.queryByRole('table')).toBeNull();
  });

  it('says what Back up now needs instead of offering it without a schedule', async () => {
    mount([{ state: 'unknown', schedule: '', next_run: undefined }]);

    expect(await screen.findByText(/Back up now needs a schedule\. Set one, then restart msgvault\./)).toBeDefined();
    expect(screen.getByText('msgvault backup create')).toBeDefined();
    expect(screen.getByRole('status')).toBeDefined();
    expect(screen.getByText('Not scheduled')).toBeDefined();
    expect(button()).toBeNull();
  });

  it('says when msgvault takes the first snapshot', async () => {
    mount([{ state: 'never_run', snapshots: [] }]);

    expect(await screen.findByText('No snapshots yet. The schedule above sets when msgvault takes them.')).toBeDefined();
    expect(screen.getByRole('status')).toBeDefined();
    expect(screen.queryByRole('table')).toBeNull();
    expect(button()).not.toBeNull();
  });

  it('keeps asking while msgvault does not answer, and keeps the last snapshots', async () => {
    vi.useFakeTimers();
    const { requests } = mount(['down', { state: 'running' }, 'down', 'down', {}]);
    await vi.advanceTimersByTimeAsync(0);
    expect(screen.getByText("Can't reach msgvault. Trying again…")).toBeDefined();
    expect(screen.queryByRole('region', { name: 'Status' })).toBeNull();

    await vi.advanceTimersByTimeAsync(5_000);
    expect(screen.getByText('Running')).toBeDefined();
    await vi.advanceTimersByTimeAsync(5_000);

    expect(screen.getByText("Can't reach msgvault. Trying again…")).toBeDefined();
    expect(screen.queryByText('Running')).toBeNull();
    expect(screen.getByText('Checked')).toBeDefined();
    expect(button()!.getAttribute('aria-disabled') ?? String(button()!.disabled)).toBe('true');

    await vi.advanceTimersByTimeAsync(10_000);
    expect(reads(requests)).toBe(5);
    expect(screen.queryByText(/Can't reach msgvault/)).toBeNull();
    expect(screen.getByText('On time')).toBeDefined();
    await vi.advanceTimersByTimeAsync(20_000);
    expect(reads(requests)).toBe(5);
  });

  it.each([
    { error: 'opening backup repository: not found', snapshots: [] },
    { error: 'reading backup status: bad', snapshots: [{ ...snapshot, check: 'not_checked' as const }] },
  ])('shows available snapshots without an empty message for $error', async ({ error, snapshots }) => {
    mount([{ state: 'unknown', error, snapshots }]);

    expect(await screen.findByText("Can't read the backup status.")).toBeDefined();
    expect(screen.getByText(error)).toBeDefined();
    expect(screen.queryByText(/No snapshots yet/)).toBeNull();
    expect(screen.queryByRole('table') !== null).toBe(snapshots.length > 0);
  });

  it('warns about old snapshots left behind without calling the backup failed', async () => {
    mount([{ prune_failed: true, error: 'removing snapshot: denied' }]);

    expect(await screen.findByText("The backup passed its check, but older snapshots couldn't be removed.")).toBeDefined();
    expect(screen.getByText('On time')).toBeDefined();
  });
});
