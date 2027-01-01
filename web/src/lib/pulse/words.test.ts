import { describe, expect, it } from 'vitest';
import { activityDays, compareFourWeeks, dateWhen, dayLine, noDueDate, pastDue } from './words';

const birthday = { person_id: 1, date_kind: 'birthday', days_until: 7, on: '2027-01-08' };
const anniversary = { ...birthday, date_kind: 'anniversary' };
const coverage = { total: 4, scheduled: 3, overdue: 0, no_list: 1, unknown: 0 };

describe('Pulse labels', () => {
  it.each([
    [0, 'Less than a day'], [1, '1 day'], [14, '14 days'], [15, '2 weeks'],
    [60, '8 weeks'], [61, '2 months'], [75, '2 months'],
  ] as const)('rounds %i days down', (days, label) => {
    expect(pastDue(days)).toBe(`${label} past due`);
  });

  it('uses calendar dates beyond tomorrow', () => {
    expect(dateWhen({ ...birthday, days_until: 0 })).toBe('Today');
    expect(dateWhen({ ...birthday, days_until: 1 })).toBe('Tomorrow');
    expect(dateWhen(birthday)).toBe('Friday, Jan 8');
  });

  it('counts only the dates shown and uses the full overdue count', () => {
    expect(dayLine([birthday], coverage, false)).toBe('1 birthday this week');
    expect(dayLine([birthday, birthday], { ...coverage, overdue: 3 }, false)).toBe('3 overdue · 2 birthdays this week');
    expect(dayLine([anniversary, birthday], coverage, false)).toBe('2 dates this week');
    expect(dayLine([], { ...coverage, overdue: 1 }, false)).toBe('1 overdue');
    expect(dayLine([], coverage, false)).toBe('All caught up');
    expect(dayLine([], { ...coverage, scheduled: 0, no_list: 4 }, false)).toBe('Nothing due today');
    // An unknown due date keeps the day from reading as all caught up.
    expect(dayLine([], { ...coverage, scheduled: 2, unknown: 1 }, false)).toBe('Nothing due today');
    expect(dayLine([birthday], { ...coverage, scheduled: 2, overdue: 2, unknown: 1 }, false)).toBe('2 overdue · 1 birthday this week');
    // Stale due dates still count what is there, but never claim that nothing is.
    expect(dayLine([], { ...coverage, overdue: 1 }, true)).toBe('1 overdue');
    expect(dayLine([], coverage, true)).toBeUndefined();
  });

  it('counts the people without a due date', () => {
    expect(noDueDate(1)).toBe('1 person on a contact list has no due date yet.');
    expect(noDueDate(3)).toBe('3 people on a contact list have no due date yet.');
  });
});

describe('Pulse activity', () => {
  it('fills civil days through today and names only channels with activity', () => {
    const days = activityDays('2026-09-17', [
      { date: '2026-09-16', email: 2, chat: 3, meeting: 1, other: 0 },
      { date: '2026-09-15', email: 0, chat: 0, meeting: 0, other: 1 },
    ]);
    expect(days).toHaveLength(84);
    expect(days[0].date).toBe('2026-06-26');
    expect(days.slice(-3)).toEqual([
      { date: '2026-09-15', count: 1, label: 'Tue, Sep 15: 1 other message' },
      { date: '2026-09-16', count: 6, label: 'Wed, Sep 16: 2 emails, 3 chat messages, 1 meeting' },
      { date: '2026-09-17', count: 0, label: 'Thu, Sep 17: No activity' },
    ]);
  });

  it('compares adjacent 28-day periods including today', () => {
    const days = activityDays('2027-01-01', []);
    days[27].count = 10;
    expect(compareFourWeeks(days)).toBe('0 messages and meetings in the last four weeks\u00a0· same as the four before');
    days[28].count = 2;
    days[55].count = 1;
    expect(compareFourWeeks(days)).toContain('3 fewer than the four before');
    days[56].count = 4;
    days[83].count = 5;
    expect(compareFourWeeks(days)).toBe('9 messages and meetings in the last four weeks\u00a0· 6 more than the four before');
  });

  it('adds a streak from two days, even while due dates are updating', () => {
    expect(dayLine([], coverage, true, 1)).toBeUndefined();
    expect(dayLine([], coverage, true, 2)).toBe('2 days in a row');
    expect(dayLine([birthday], coverage, false, 12)).toBe('1 birthday this week · 12 days in a row');
  });
});
