import type { Page } from '@playwright/test';
import type { PersonReminder, PulseResponse } from '../src/lib/api/generated/models';
import { overduePerson } from '../src/lib/directory/entity-data.test-support';
import { stubShell } from './kit-ui';

const people = [
  overduePerson(7, 'Alex Example', 75),
  // A long unbroken name has to wrap on a phone.
  overduePerson(8, 'Maximilianbartholomewplaceholderfeatherstonehaughoftheharborsurveygroup', 22),
];

export const pulse: PulseResponse = {
  today: '2027-01-01',
  timezone: 'UTC',
  stale: false,
  dates: [
    { person_id: 9, display_name: 'Morgan Sample', date_kind: 'birthday', on: '2027-01-02', days_until: 1 },
    { person_id: 10, display_name: 'Jordan Sample', date_kind: 'anniversary', on: '2027-01-08', days_until: 7 },
  ],
  people,
  cadence_coverage: { total: 6, no_list: 2, scheduled: 4, overdue: 2, unknown: 0 },
};

const reminder = (id: number, person_name: string, title: string, effective_date: string): PersonReminder => ({
  id, person_id: 10 + id, person_name, title, due_date: effective_date, effective_date,
  created_at: '2026-12-01T00:00:00Z', updated_at: '2026-12-01T00:00:00Z',
});

export const reminders = [
  reminder(1, 'Casey Example', 'Return the borrowed projector', '2026-12-29'),
  reminder(2, 'Ada Example', 'Send the deck', '2027-01-01'),
  // A long unbroken title has to wrap on a phone.
  reminder(3, 'Ada Example', 'Confirmthespringgatheringvenuebookingreferencewiththeharboroffice', '2027-01-05'),
];

/** Mocks the daemon for the Pulse workspace and the People page a row opens. */
export async function installPulse(page: Page): Promise<void> {
  await stubShell(page);
  await page.route('**/api/v1/people/directory**', (route) => route.fulfill({ json: { people } }));
  await page.route('**/api/v1/pulse', (route) => route.fulfill({ json: pulse }));
  const done = new Set<number>();
  await page.route(/\/api\/v1\/reminders([/?]|$)/, (route) => {
    const [, id, action] = /reminders\/(\d+)\/(\w+)/.exec(route.request().url()) ?? [];
    if (!id) return route.fulfill({ json: { reminders: reminders.filter((row) => !done.has(row.id)) } });
    if (action === 'complete') done.add(Number(id));
    else if (action === 'reopen') done.delete(Number(id));
    return route.fulfill({ json: reminders.find((row) => row.id === Number(id)) });
  });
}
