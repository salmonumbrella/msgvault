import { describe, expect, it } from 'vitest';
import { dateWhen, dayLine, noDueDate, pastDue, reminderGroups, reminderWhen } from './words';

const birthday = { person_id: 1, date_kind: 'birthday', days_until: 7, on: '2027-01-08' };
const anniversary = { ...birthday, date_kind: 'anniversary' };
const coverage = { total: 4, scheduled: 3, overdue: 0, no_list: 1, unknown: 0 };

const today = '2027-01-01';
const noReminders = { overdue: 0, today: 0, loaded: true };
const reminder = {
  id: 1, person_id: 1, person_name: 'Ada Example', title: 'Send the deck',
  due_date: '2026-12-29', effective_date: '2026-12-29',
  created_at: '2026-12-28T00:00:00Z', updated_at: '2026-12-28T00:00:00Z',
};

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

  it.each([
    ['2026-12-29', '3 days overdue'],
    ['2026-12-31', '1 day overdue'],
    ['2027-01-01', 'Today'],
    ['2027-01-02', 'Tomorrow'],
    ['2027-01-08', 'Friday, Jan 8'],
  ])('labels a reminder effective on %s', (effective_date, label) => {
    expect(reminderWhen({ ...reminder, effective_date }, today)).toBe(label);
  });

  it('groups by effective date through the seventh day, including snoozes', () => {
    const dueToday = { ...reminder, id: 2, due_date: today, effective_date: today };
    const snoozed = { ...reminder, id: 3, snoozed_until: '2027-01-02', effective_date: '2027-01-02' };
    const last = { ...reminder, id: 4, due_date: '2027-01-08', effective_date: '2027-01-08' };
    const later = { ...reminder, id: 5, due_date: '2027-01-09', effective_date: '2027-01-09' };
    expect(reminderGroups([reminder, dueToday, snoozed, last, later], today)).toEqual({
      overdue: [reminder], today: [dueToday], week: [snoozed, last],
    });
  });

  it('puts reminders before people and dates', () => {
    expect(dayLine([], coverage, false, { overdue: 1, today: 0, loaded: true })).toBe('1 reminder overdue');
    expect(dayLine([], coverage, false, { overdue: 0, today: 2, loaded: true })).toBe('2 reminders due today');
    expect(dayLine([birthday], { ...coverage, overdue: 3 }, false, { overdue: 2, today: 1, loaded: true }))
      .toBe('2 reminders overdue · 1 reminder due today · 3 people to catch up with · 1 birthday this week');
  });

  it('keeps known counts but omits empty summaries when reminders fail to load', () => {
    const unavailable = { ...noReminders, loaded: false };
    expect(dayLine([], coverage, false, unavailable)).toBeUndefined();
    expect(dayLine([], { ...coverage, scheduled: 0 }, false, unavailable)).toBeUndefined();
    expect(dayLine([birthday], coverage, false, unavailable)).toBe('1 birthday this week');
  });

  it('counts only the dates shown and uses the full overdue count', () => {
    expect(dayLine([birthday], coverage, false, noReminders)).toBe('1 birthday this week');
    expect(dayLine([birthday, birthday], { ...coverage, overdue: 3 }, false, noReminders)).toBe('3 people to catch up with · 2 birthdays this week');
    expect(dayLine([anniversary, birthday], coverage, false, noReminders)).toBe('2 dates this week');
    expect(dayLine([], { ...coverage, overdue: 1 }, false, noReminders)).toBe('1 person to catch up with');
    expect(dayLine([], coverage, false, noReminders)).toBe('All caught up');
    expect(dayLine([], { ...coverage, scheduled: 0, no_list: 4 }, false, noReminders)).toBe('Nothing due today');
    // An unknown due date keeps the day from reading as all caught up.
    expect(dayLine([], { ...coverage, scheduled: 2, unknown: 1 }, false, noReminders)).toBe('Nothing due today');
    expect(dayLine([birthday], { ...coverage, scheduled: 2, overdue: 2, unknown: 1 }, false, noReminders)).toBe('2 people to catch up with · 1 birthday this week');
    // Stale due dates still count what is there, but never claim that nothing is.
    expect(dayLine([], { ...coverage, overdue: 1 }, true, noReminders)).toBe('1 person to catch up with');
    expect(dayLine([], coverage, true, noReminders)).toBeUndefined();
  });

  it('counts the people without a due date', () => {
    expect(noDueDate(1)).toBe('1 person on a contact list has no due date yet.');
    expect(noDueDate(3)).toBe('3 people on a contact list have no due date yet.');
  });
});
