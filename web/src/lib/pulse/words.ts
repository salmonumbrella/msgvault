import type { ActivityGridDay } from '@kenn-io/kit-ui';
import type { DirectoryCadenceCoverage, PulseActivityDay, UpcomingPersonDate } from '../api/generated/models';
import { plural } from '../operations/labels';
import { addDays, dayHeading, shortDayHeading } from '../timeline/format';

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

export function noDueDate(count: number): string {
  return count === 1
    ? '1 person on a contact list has no due date yet.'
    : `${count} people on a contact list have no due date yet.`;
}

export function dayLine(dates: UpcomingPersonDate[], coverage: DirectoryCadenceCoverage, stale: boolean, streak = 0): string | undefined {
  const parts = [];
  if (coverage.overdue) parts.push(`${coverage.overdue} overdue`);
  if (dates.length) {
    const unit = dates.every((date) => date.date_kind === 'birthday') ? 'birthday' : 'date';
    parts.push(`${plural(dates.length, unit)} this week`);
  }
  // While due dates are being updated, an empty count doesn't show that nothing is due.
  if (!parts.length && !stale) parts.push(coverage.scheduled && !coverage.unknown ? 'All caught up' : 'Nothing due today');
  if (streak >= 2) parts.push(`${streak} days in a row`);
  return parts.join(' · ') || undefined;
}

export function activityDays(today: string, activity: PulseActivityDay[]): ActivityGridDay[] {
  const byDate = new Map(activity.map(day => [day.date, day]));
  return Array.from({ length: 84 }, (_, index) => {
    const date = addDays(today, index - 83);
    const { email = 0, chat = 0, meeting = 0, other = 0 } = byDate.get(date) ?? {};
    const counts = [
      email && plural(email, 'email'), chat && plural(chat, 'chat message'),
      meeting && plural(meeting, 'meeting'), other && plural(other, 'other message'),
    ].filter(Boolean).join(', ');
    return { date, count: email + chat + meeting + other, label: `${shortDayHeading(date)}: ${counts || 'No activity'}` };
  });
}

export function compareFourWeeks(days: ActivityGridDay[]): string {
  const total = (period: ActivityGridDay[]) => period.reduce((sum, day) => sum + day.count, 0);
  const recent = total(days.slice(-28));
  const change = recent - total(days.slice(-56, -28));
  const comparison = change === 0 ? 'same as' : `${Math.abs(change)} ${change > 0 ? 'more' : 'fewer'} than`;
  const unit = recent === 1 ? 'message or meeting' : 'messages and meetings';
  // The space before the dot doesn't break, so a wrapped line never starts with it.
  return `${recent} ${unit} in the last four weeks\u00a0· ${comparison} the four before`;
}
