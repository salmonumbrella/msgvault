import type { DirectoryCadenceCoverage, UpcomingPersonDate } from '../api/generated/models';
import { plural } from '../operations/labels';
import { dayHeading } from '../timeline/format';

export function pastDue(days: number): string {
  if (days === 0) return 'Less than a day past due';
  if (days <= 14) return `${plural(days, 'day')} past due`;
  if (days <= 60) return `${plural(Math.floor(days / 7), 'week')} past due`;
  return `${plural(Math.floor(days / 30), 'month')} past due`;
}

export function dateWhen(date: UpcomingPersonDate): string {
  if (date.days_until === 0) return 'Today';
  if (date.days_until === 1) return 'Tomorrow';
  return dayHeading(date.on, date.on.slice(0, 4));
}

export function dateWhat(date: UpcomingPersonDate): string {
  if (date.date_kind === 'birthday') return 'Birthday';
  if (date.date_kind === 'anniversary') return 'Anniversary';
  return date.label || 'Date';
}

export function noDueDate(count: number): string {
  return count === 1
    ? '1 person on a contact list has no due date yet.'
    : `${count} people on a contact list have no due date yet.`;
}

export function dayLine(dates: UpcomingPersonDate[], coverage: DirectoryCadenceCoverage): string {
  const parts = [];
  if (coverage.overdue) parts.push(`${coverage.overdue} overdue`);
  if (dates.length) {
    const unit = dates.every((date) => date.date_kind === 'birthday') ? 'birthday' : 'date';
    parts.push(`${plural(dates.length, unit)} this week`);
  }
  if (parts.length) return parts.join(' · ');
  // With a due date still unknown, neither empty line is known to be true.
  if (coverage.unknown) return '';
  return coverage.scheduled ? 'All caught up' : 'Nothing due today';
}
