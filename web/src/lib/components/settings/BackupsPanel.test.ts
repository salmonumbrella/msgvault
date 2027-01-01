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
  running: false,
  next_run: '2026-01-03T03:00:00Z',
  check_failed: false,
  prune_failed: false,
  snapshots: [snapshot],
};
const saved = { repo: '/backups', schedule: '0 3 * * *', keep: 7 };

/** Answers each read with the next status, repeating the last. `down` fails that read. */
function mount(
  statuses: (Partial<BackupStatusResponse> | 'down')[],
  start = () => Response.json({ disposition: 'started' }, { status: 202 }),
  settings = saved,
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
  return { requests, ...render(BackupsPanel, { client, saved: settings }) };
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
      screen.getByText('Keeps the newest 7 snapshots and any they need to restore. Removes the rest, including ones you took yourself.'),
    ).toBeDefined();
  });

  it('starts a backup and asks again only while it runs', async () => {
    vi.useFakeTimers();
    const { requests } = mount([{}, { running: true }, { running: true }, {}]);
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

  it('stops asking when it leaves the page', async () => {
    vi.useFakeTimers();
    const { requests, unmount } = mount([{ running: true }]);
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

    expect(await screen.findByText("Couldn't start a backup. msgvault may be restarting.")).toBeDefined();
    expect(screen.getByText('scheduler stopped')).toBeDefined();
  });

  it('explains how to start when no folder is in use', async () => {
    mount([{ state: 'none', repo: '', schedule: '', keep: 7, snapshots: [] }], undefined, {
      repo: '',
      schedule: '',
      keep: 7,
    });

    expect(await screen.findByText(/No backup folder is set/)).toBeDefined();
    expect(button()).toBeNull();
    expect(screen.queryByRole('table')).toBeNull();
  });

  it('offers a command to run instead of the button without a schedule', async () => {
    mount([{ state: 'unknown', schedule: '', next_run: undefined, snapshots: [] }], undefined, {
      ...saved,
      schedule: '',
    });

    expect(await screen.findByText('Set a schedule to use Back up now. You can run this any time:')).toBeDefined();
    expect(screen.getByRole('button', { name: /msgvault backup create/ })).toBeDefined();
    expect(screen.getByText('Not scheduled')).toBeDefined();
    expect(screen.getByText('No snapshots yet.')).toBeDefined();
    expect(button()).toBeNull();
  });

  it('says saved settings wait for a restart', async () => {
    mount([{ state: 'unknown', schedule: '' }]);

    expect(await screen.findByText('Your saved backup settings apply after msgvault restarts.')).toBeDefined();
    expect(screen.queryByText(/Set a schedule/)).toBeNull();
    expect(button()).toBeNull();
  });

  it.each(['/other', ''])('says a saved folder of %o waits for a restart', async (repo) => {
    mount([{}], undefined, { ...saved, repo });

    expect(await screen.findByText('Your saved backup settings apply after msgvault restarts.')).toBeDefined();
  });

  it('calls the status unknown while msgvault does not answer, and keeps the last snapshots', async () => {
    vi.useFakeTimers();
    mount([{ running: true }, 'down', {}]);
    await vi.advanceTimersByTimeAsync(5_000);

    expect(screen.getByText("Can't reach msgvault, so the backup status is unknown.")).toBeDefined();
    expect(screen.queryByText('Running')).toBeNull();
    expect(screen.getByText('Checked')).toBeDefined();

    await vi.advanceTimersByTimeAsync(5_000);
    expect(screen.queryByText(/Can't reach msgvault/)).toBeNull();
    expect(screen.getByText('On time')).toBeDefined();
  });

  it('drops the last status sentence when a retry cannot reach msgvault', async () => {
    mount([{ state: 'unknown', error: 'opening backup repository: not found', snapshots: [] }, 'down']);
    await screen.findByText("Can't read the backup folder.");

    await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));

    expect(await screen.findByText("Can't reach msgvault, so the backup status is unknown.")).toBeDefined();
    expect(screen.queryByText("Can't read the backup folder.")).toBeNull();
  });

  it('shows an unreadable folder instead of an empty list, and retries', async () => {
    const { requests } = mount([
      { state: 'unknown', error: 'opening backup repository: not found', snapshots: [] },
      {},
    ]);

    expect(await screen.findByText("Can't read the backup folder.")).toBeDefined();
    expect(screen.getByText('opening backup repository: not found')).toBeDefined();
    expect(screen.queryByText('No snapshots yet.')).toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));

    expect(await screen.findByText('Checked')).toBeDefined();
    expect(reads(requests)).toBe(2);
  });

  it('warns about old snapshots left behind without calling the backup failed', async () => {
    mount([{ prune_failed: true, error: 'removing snapshot: denied' }]);

    expect(await screen.findByText("The backup passed its check, but older snapshots couldn't be removed.")).toBeDefined();
    expect(screen.getByText('On time')).toBeDefined();
  });
});
