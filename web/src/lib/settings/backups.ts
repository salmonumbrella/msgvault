import type { ChipTone } from '@kenn-io/kit-ui';
import type { BackupSnapshotCheck, BackupStatusResponse } from '../api/generated/models';
import { formatShortDateTime } from '../util/format';

export interface BackupChip {
  label: string;
  tone: ChipTone;
}

export interface BackupSummary {
  /** Absent when no folder is in use. */
  chip?: BackupChip;
  text: string;
  /** Set when the sentence belongs in a notice with the daemon's error. A warning means the status can't be read. */
  notice?: 'warning' | 'error';
}

// The daemon keeps only its latest pass, so an older snapshot may have passed one.
const CHECKS: Readonly<Record<BackupSnapshotCheck, BackupChip>> = {
  checked: { label: 'Checked', tone: 'success' },
  failed: { label: 'Problem', tone: 'danger' },
  not_checked: { label: 'No result', tone: 'muted' },
};

export function backupCheckChip(check: BackupSnapshotCheck): BackupChip {
  return CHECKS[check];
}

/** The daemon decides the state. */
export function backupSummary(status: BackupStatusResponse): BackupSummary {
  const { state, error, prune_failed, attempted_at, snapshots } = status;
  switch (state) {
    case 'none':
      return { text: '' };
    case 'running':
      // An error here means the folder or its saved results can't be read.
      if (error) {
        return { chip: { label: 'Running', tone: 'info' }, text: "Can't read the backup status.", notice: 'warning' };
      }
      return {
        chip: { label: 'Running', tone: 'info' },
        text: 'msgvault is taking or checking a backup, or waiting for other work to finish.',
      };
    case 'unknown':
      // A failed removal sends its own error, which says nothing about reading.
      if (error && !prune_failed) {
        return { chip: { label: 'Unknown', tone: 'warning' }, text: "Can't read the backup status.", notice: 'warning' };
      }
      return { chip: { label: 'Unknown', tone: 'muted' }, text: '' };
    case 'failed':
      return {
        chip: { label: 'Failed', tone: 'danger' },
        text: attempted_at
          ? `The backup on ${formatShortDateTime(attempted_at)} failed.`
          : snapshots[0]?.check === 'failed'
            ? "The newest snapshot didn't pass its check."
            : 'The last backup failed.',
        notice: 'error',
      };
    case 'never_run':
      return { chip: { label: 'Never run', tone: 'muted' }, text: '' };
    case 'overdue':
      return {
        chip: { label: 'Overdue', tone: 'warning' },
        text: 'A scheduled time has passed since the newest snapshot.',
      };
    case 'on_time':
      return { chip: { label: 'On time', tone: 'success' }, text: '' };
  }
}
