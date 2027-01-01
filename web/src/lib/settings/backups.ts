import type { ChipTone } from '@kenn-io/kit-ui';
import type { BackupSnapshotCheck, BackupStatusResponse } from '../api/generated/models';

export interface BackupChip {
  label: string;
  tone: ChipTone;
}

export interface BackupSummary {
  /** Absent when no folder is in use. */
  chip?: BackupChip;
  text: string;
  /** Set when the sentence belongs in a notice with the daemon's error. */
  notice?: 'warning' | 'error';
  /** The folder couldn't be read, so its snapshots are unknown. */
  unreadable?: boolean;
}

// The daemon keeps only its latest check result, so an older snapshot may have passed one.
const CHECKS: Readonly<Record<BackupSnapshotCheck, BackupChip>> = {
  checked: { label: 'Checked', tone: 'success' },
  failed: { label: 'Problem', tone: 'danger' },
  not_checked: { label: 'No result', tone: 'muted' },
};

export function backupCheckChip(check: BackupSnapshotCheck): BackupChip {
  return CHECKS[check];
}

const RUNNING: BackupSummary = {
  chip: { label: 'Running', tone: 'info' },
  text: 'msgvault is taking or checking a backup, or waiting for other work to finish.',
};

/** The daemon decides the state. A run in progress is sent separately and replaces it. */
export function backupSummary(status: BackupStatusResponse): BackupSummary {
  const { state, running, check_failed, prune_failed } = status;
  // A failed removal has its own warning; the folder and the result file were both read.
  const error = prune_failed ? undefined : status.error;
  // An unknown state with an error is the folder, unless the daemon says it was its own result file.
  const unreadable = state === 'unknown' && !!error && !error.startsWith('reading backup status');
  if (running) return { ...RUNNING, unreadable };
  switch (state) {
    case 'none':
      return { text: '' };
    case 'unknown':
      return {
        chip: { label: 'Unknown', tone: error ? 'warning' : 'muted' },
        text: !error
          ? "No schedule is set, so msgvault can't tell whether a backup is due."
          : unreadable
            ? "Can't read the backup folder."
            : "Can't read the result of the last backup.",
        notice: error ? 'warning' : undefined,
        unreadable,
      };
    case 'failed':
      return {
        chip: { label: 'Failed', tone: 'danger' },
        text: check_failed ? "The last backup didn't pass its check." : 'The last backup failed.',
        notice: 'error',
      };
    case 'never_run':
      return { chip: { label: 'Never run', tone: 'muted' }, text: '' };
    case 'overdue':
      return {
        chip: { label: 'Overdue', tone: 'warning' },
        text: 'A scheduled time has passed since the last backup.',
      };
    case 'on_time':
      return { chip: { label: 'On time', tone: 'success' }, text: '' };
  }
}
