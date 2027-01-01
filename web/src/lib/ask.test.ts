import { expect, it } from 'vitest';
import type { AskStarterKind } from './api/generated/models';
import { drawStarters, groupHistory, historyLine } from './ask';

it('draws every kind before a repeat, up to six or the whole short pool', () => {
  const kinds: AskStarterKind[] = ['place', 'place', 'place', 'category', 'category', 'organization', 'general'];
  const pool = kinds.map((kind, i) => ({ kind, text: String(i) }));
  const draw = drawStarters(pool, () => 0.99);
  expect(draw.map(item => item.text)).toEqual(['0', '3', '5', '6', '1', '4']);
  expect(drawStarters(pool.slice(0, 2), () => 0)).toEqual([pool[1], pool[0]]);
});

it('groups by local days across months and keeps pinned rows separate', () => {
  const now = new Date(2026, 2, 2, 2);
  const entries = [2, 2, 1, 0, -6, -7, -30].map((day, i) => ({
    id: i + 1, question: `Question ${i + 1}`, pinned: i === 0, run_count: 1, result_count: i,
    last_run_at: new Date(2026, 2, day).toISOString(),
  }));
  expect(groupHistory(entries, now).map(([label, rows]) => [label, rows.map(row => row.id)])).toEqual([
    ['Pinned', [1]], ['Today', [2]], ['Yesterday', [3]], ['This week', [4, 5]],
    ['February 2026', [6]], ['January 2026', [7]],
  ]);
  expect(historyLine(entries[0]!, now)).toBe('no matches · 2 hours ago');
  expect(historyLine(entries[1]!, now)).toBe('1 person · 2 hours ago');
});
