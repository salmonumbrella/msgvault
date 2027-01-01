import { describe, expect, it } from 'vitest';
import { dateWhat, dateWhen, dayLine, noDueDate, pastDue } from './words';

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

  it('names standard and custom dates', () => {
    expect(dateWhat(birthday)).toBe('Birthday');
    expect(dateWhat(anniversary)).toBe('Anniversary');
    expect(dateWhat({ ...birthday, date_kind: 'custom', label: 'Graduation' })).toBe('Graduation');
    expect(dateWhat({ ...birthday, date_kind: 'custom' })).toBe('Date');
  });

  it('counts only the dates shown and uses the full overdue count', () => {
    expect(dayLine([birthday], coverage)).toBe('1 birthday this week');
    expect(dayLine([birthday, birthday], { ...coverage, overdue: 3 })).toBe('3 overdue · 2 birthdays this week');
    expect(dayLine([anniversary, birthday], coverage)).toBe('2 dates this week');
    expect(dayLine([anniversary], coverage)).toBe('1 date this week');
    expect(dayLine([], { ...coverage, overdue: 1 })).toBe('1 overdue');
    expect(dayLine([], coverage)).toBe('All caught up');
    expect(dayLine([], { ...coverage, scheduled: 0 })).toBe('Nothing due today');
  });

  it('claims nothing about an empty day while a due date is unknown', () => {
    expect(dayLine([], { ...coverage, unknown: 1 })).toBe('');
    expect(dayLine([], { ...coverage, scheduled: 0, unknown: 3 })).toBe('');
    expect(dayLine([birthday], { ...coverage, overdue: 2, unknown: 3 })).toBe('2 overdue · 1 birthday this week');
  });

  it('counts the people without a due date', () => {
    expect(noDueDate(1)).toBe('1 person on a contact list has no due date yet.');
    expect(noDueDate(3)).toBe('3 people on a contact list have no due date yet.');
  });
});
