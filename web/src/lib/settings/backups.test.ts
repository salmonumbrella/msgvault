import { describe, expect, it } from 'vitest';

import { backupCheckChip, backupSummary } from './backups';
import type { BackupSnapshot, BackupStatusResponse } from '../api/generated/models';
import { formatShortDateTime } from '../util/format';

const base: BackupStatusResponse = {
  repo: '/backups',
  schedule: '0 3 * * *',
  keep: 7,
  state: 'on_time',
  snapshots: [],
};
const checked: BackupSnapshot = {
  snapshot_id: 'S1',
  created_at: '2026-01-02T03:00:00Z',
  messages: 10,
  bytes_added: 2048,
  check: 'checked',
};
const attempted = '2026-01-03T03:00:00Z';
const summary = (extra: Partial<BackupStatusResponse>) => backupSummary({ ...base, ...extra });

describe('backupSummary', () => {
  it.each([
    [{ state: 'on_time', snapshots: [checked] }, 'On time', 'success', '', undefined],
    [{ state: 'never_run' }, 'Never run', 'muted', '', undefined],
    [{ state: 'overdue', snapshots: [checked] }, 'Overdue', 'warning', 'A scheduled time has passed since the newest snapshot.', undefined],
    [
      { state: 'running' },
      'Running',
      'info',
      'msgvault is taking or checking a backup, or waiting for other work to finish.',
      undefined,
    ],
    [
      { state: 'running', error: 'listing snapshots: gone' },
      'Running',
      'info',
      "Can't read the backup status.",
      'warning',
    ],
    [
      { state: 'failed', error: 'disk full', attempted_at: attempted, snapshots: [{ ...checked, check: 'failed' }] },
      'Failed',
      'danger',
      `The backup on ${formatShortDateTime(attempted)} failed.`,
      'error',
    ],
    [
      { state: 'failed', error: 'pack missing', snapshots: [{ ...checked, check: 'failed' }] },
      'Failed',
      'danger',
      "The newest snapshot didn't pass its check.",
      'error',
    ],
    [
      { state: 'failed', error: 'disk full', attempted_at: attempted },
      'Failed',
      'danger',
      `The backup on ${formatShortDateTime(attempted)} failed.`,
      'error',
    ],
    [{ state: 'failed', error: 'disk full' }, 'Failed', 'danger', 'The last backup failed.', 'error'],
    [{ state: 'unknown' }, 'Unknown', 'muted', '', undefined],
    [{ state: 'unknown', prune_failed: true, error: 'removing snapshot: denied' }, 'Unknown', 'muted', '', undefined],
    [
      { state: 'unknown', error: 'opening backup repository: gone' },
      'Unknown',
      'warning',
      "Can't read the backup status.",
      'warning',
    ],
  ] as const)('puts %o into words', (extra, label, tone, text, notice) => {
    expect(summary(extra as Partial<BackupStatusResponse>)).toEqual({ chip: { label, tone }, text, notice });
  });

  it('has no chip without a folder', () => {
    expect(summary({ state: 'none' }).chip).toBeUndefined();
  });
});

describe('backupCheckChip', () => {
  it('shows a snapshot without a check result as No result, not as a failure', () => {
    expect(backupCheckChip('checked')).toEqual({ label: 'Checked', tone: 'success' });
    expect(backupCheckChip('failed')).toEqual({ label: 'Problem', tone: 'danger' });
    expect(backupCheckChip('not_checked')).toEqual({ label: 'No result', tone: 'muted' });
  });
});
