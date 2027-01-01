import type { AskHistoryEntry, AskStarter } from './api/generated/models';
import { formatRelativeTime } from './util/format';

export const ASK_MIN_LENGTH = 3;

export function canAsk(text: string): boolean {
  return [...text.trim()].length >= ASK_MIN_LENGTH;
}

export const generalLabels = new Map([
  ['not_contacted_3_months', 'Not contacted in over 3 months'],
  ['overdue', 'Overdue to contact'],
  ['keeping_in_touch', 'Keeping in touch'],
  ['not_keeping_in_touch', 'Not keeping in touch'],
  ['missing_email', 'No email address'],
  ['missing_phone', 'No phone number'],
  ['missing_place', 'No location'],
]);

export function drawStarters(pool: AskStarter[], random = Math.random): AskStarter[] {
  const shuffled = [...pool];
  for (let i = shuffled.length - 1; i > 0; i--) {
    const j = Math.floor(random() * (i + 1));
    [shuffled[i], shuffled[j]] = [shuffled[j]!, shuffled[i]!];
  }
  const rounds: AskStarter[][] = [];
  for (const item of shuffled) {
    let round = rounds.find(items => !items.some(other => other.kind === item.kind));
    if (!round) rounds.push(round = []);
    round.push(item);
  }
  return rounds.flat().slice(0, 6);
}

export function groupHistory(entries: AskHistoryEntry[], now: Date) {
  const midnight = (days: number) => new Date(now.getFullYear(), now.getMonth(), now.getDate() - days);
  const today = midnight(0), yesterday = midnight(1), week = midnight(8);
  const groups = new Map<string, AskHistoryEntry[]>();
  for (const entry of entries) {
    const date = new Date(entry.last_run_at);
    const label = entry.pinned ? 'Pinned' : date >= today ? 'Today' : date >= yesterday ? 'Yesterday'
      : date >= week ? 'This week' : date.toLocaleDateString('en-US', { month: 'long', year: 'numeric' });
    if (!groups.has(label)) groups.set(label, []);
    groups.get(label)!.push(entry);
  }
  return [...groups];
}

export function historyLine({ result_count: count, last_run_at }: AskHistoryEntry, now: Date) {
  const people = count === 0 ? 'no matches' : count === 1 ? '1 person' : `${count.toLocaleString('en-US')} people`;
  return `${people} · ${formatRelativeTime(last_run_at, now)}`;
}
