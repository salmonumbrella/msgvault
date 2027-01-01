import { describe, expect, it } from 'vitest';
import { dateWhen, dayLine, noDueDate, pastDue } from './words';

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
