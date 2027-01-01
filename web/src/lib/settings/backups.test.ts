import { describe, expect, it } from 'vitest';

import { backupCheckChip, backupSummary } from './backups';
import type { BackupStatusResponse } from '../api/generated/models';

const base: BackupStatusResponse = {
  repo: '/backups',
  schedule: '0 3 * * *',
  keep: 7,
  state: 'on_time',
  running: false,
  check_failed: false,
  prune_failed: false,
  snapshots: [],
};
const summary = (extra: Partial<BackupStatusResponse>) => backupSummary({ ...base, ...extra });

describe('backupSummary', () => {
  it.each([
    [{ state: 'on_time' }, { label: 'On time', tone: 'success' }, ''],
    [{ state: 'never_run' }, { label: 'Never run', tone: 'muted' }, ''],
    [{ state: 'overdue' }, { label: 'Overdue', tone: 'warning' }, 'A scheduled time has passed since the last backup.'],
    [{ state: 'failed' }, { label: 'Failed', tone: 'danger' }, 'The last backup failed.'],
    [
      { state: 'failed', check_failed: true },
      { label: 'Failed', tone: 'danger' },
      "The last backup didn't pass its check.",
    ],
    [
      { state: 'unknown' },
      { label: 'Unknown', tone: 'muted' },
      "No schedule is set, so msgvault can't tell whether a backup is due.",
    ],
    [
      { state: 'unknown', prune_failed: true, error: 'removing snapshot: denied' },
      { label: 'Unknown', tone: 'muted' },
      "No schedule is set, so msgvault can't tell whether a backup is due.",
    ],
    [
      { state: 'unknown', error: 'opening backup repository: gone' },
      { label: 'Unknown', tone: 'warning' },
      "Can't read the backup folder.",
    ],
    [
      { state: 'unknown', error: 'reading backup status: bad' },
      { label: 'Unknown', tone: 'warning' },
      "Can't read the result of the last backup.",
    ],
    [
      { state: 'failed', running: true },
      { label: 'Running', tone: 'info' },
      'msgvault is taking or checking a backup, or waiting for other work to finish.',
    ],
  ] as const)('puts %o into words', (extra, chip, text) => {
    expect(summary(extra)).toMatchObject({ chip, text });
  });

  it('has no chip without a folder', () => {
    expect(summary({ state: 'none' }).chip).toBeUndefined();
  });

  it('marks only an unreadable folder as one whose snapshots are unknown', () => {
    expect(summary({ state: 'unknown', error: 'listing snapshots: denied' }).unreadable).toBe(true);
    expect(summary({ state: 'unknown', error: 'reading backup status: bad' }).unreadable).toBe(false);
    expect(summary({ state: 'unknown', running: true, error: 'listing snapshots: denied' }).unreadable).toBe(true);
    expect(summary({ state: 'unknown', prune_failed: true, error: 'removing snapshot: denied' }).unreadable).toBe(false);
  });
});

describe('backupCheckChip', () => {
  it('shows a snapshot without a check result as No result, not as a failure', () => {
    expect(backupCheckChip('checked')).toEqual({ label: 'Checked', tone: 'success' });
    expect(backupCheckChip('failed')).toEqual({ label: 'Problem', tone: 'danger' });
    expect(backupCheckChip('not_checked')).toEqual({ label: 'No result', tone: 'muted' });
  });
});
