import type { DirectoryCadenceCoverage, PersonReminder, UpcomingPersonDate } from '../api/generated/models';
import { plural } from '../operations/labels';
import { dayHeading } from '../timeline/format';

export function pastDue(days: number): string {
  if (days === 0) return 'Less than a day past due';
  if (days <= 14) return `${plural(days, 'day')} past due`;
  if (days <= 60) return `${plural(Math.floor(days / 7), 'week')} past due`;
  return `${plural(Math.floor(days / 30), 'month')} past due`;
}

export function dateWhen(date: Pick<UpcomingPersonDate, 'on' | 'days_until'>): string {
  if (date.days_until === 0) return 'Today';
  if (date.days_until === 1) return 'Tomorrow';
  return dayHeading(date.on, date.on.slice(0, 4));
}

export function reminderGroups(reminders: PersonReminder[], today: string) {
  const overdue: PersonReminder[] = [];
  const dueToday: PersonReminder[] = [];
  const week: PersonReminder[] = [];
  for (const reminder of reminders) {
    const on = reminder.effective_date;
    if (on < today) overdue.push(reminder);
    else if (on === today) dueToday.push(reminder);
    else week.push(reminder);
  }
  return { overdue, today: dueToday, week };
}

export function reminderWhen(reminder: PersonReminder, today: string): string {
  const on = reminder.effective_date;
  const days = (Date.parse(on) - Date.parse(today)) / 86_400_000;
  if (days < 0) return `${plural(-days, 'day')} overdue`;
  return dateWhen({ on, days_until: days });
}

export function noDueDate(count: number): string {
  return count === 1
    ? '1 person on a contact list has no due date yet.'
    : `${count} people on a contact list have no due date yet.`;
}

export function dayLine(
  dates: UpcomingPersonDate[],
  coverage: DirectoryCadenceCoverage,
  stale: boolean,
  reminders: { overdue: number; today: number; loaded: boolean },
): string | undefined {
  const parts = [];
  if (reminders.overdue) parts.push(`${plural(reminders.overdue, 'reminder')} overdue`);
  if (reminders.today) parts.push(`${plural(reminders.today, 'reminder')} due today`);
  if (coverage.overdue) {
    parts.push(`${coverage.overdue} ${coverage.overdue === 1 ? 'person' : 'people'} to catch up with`);
  }
  if (dates.length) {
    const unit = dates.every((date) => date.date_kind === 'birthday') ? 'birthday' : 'date';
    parts.push(`${plural(dates.length, unit)} this week`);
  }
  // Each part starts with its count; a no-break space keeps the count on the same line as its word.
  if (parts.length) return parts.map((part) => part.replace(' ', '\u00a0')).join(' · ');
  // While due dates are being updated, an empty count doesn't show that nothing is due.
  if (stale || !reminders.loaded) return undefined;
  return coverage.scheduled && !coverage.unknown ? 'All caught up' : 'Nothing due today';
}
