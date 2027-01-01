import type { Page } from '@playwright/test';
import type { PulseResponse } from '../src/lib/api/generated/models';
import { stubOperationStatus } from './kit-ui';

function person(id: number, display_name: string, days_overdue: number) {
  return {
    id, display_name, revision: 1, vcard_uid: `example-${id}`, contact_state: 'active',
    categories: [], carddav_bindings: [], organizations: [],
    cadence: { status: 'overdue' as const, stale: false, days_overdue },
  };
}

const people = [
  person(7, 'Alex Example', 75),
  // A long unbroken name has to wrap on a phone.
  person(8, 'Maximilian-Bartholomew Placeholder-Featherstonehaugh of the Harbor Survey Group', 22),
];

const pulse: PulseResponse = {
  today: '2027-01-01',
  timezone: 'UTC',
  dates: [
    { person_id: 9, display_name: 'Morgan Sample', date_kind: 'birthday', on: '2027-01-02', days_until: 1 },
    { person_id: 10, display_name: 'Jordan Sample', date_kind: 'anniversary', on: '2027-01-08', days_until: 7 },
  ],
  people,
  cadence_coverage: { total: 6, no_list: 2, scheduled: 4, overdue: 2, unknown: 0 },
};

/** Mocks the daemon for the Pulse workspace and the People page a row opens. */
export async function installPulse(page: Page): Promise<void> {
  await page.route('**/api/session', (route) => route.fulfill({ json: { auth_mode: 'loopback', https: false, plain_http_warning: false } }));
  await page.route('**/api/v1/sources/status', (route) => route.fulfill({ json: { sources: [] } }));
  await page.route('**/api/v1/saved-views', (route) => route.fulfill({ json: { saved_views: [] } }));
  await page.route('**/api/v1/explore', (route) => route.fulfill({ json: { rows: [], total_count: 0, cache_revision: 'pulse', search_provenance: {} } }));
  await stubOperationStatus(page);
  await page.route('**/api/v1/people/directory**', (route) => route.fulfill({ json: { people } }));
  await page.route('**/api/v1/pulse', (route) => route.fulfill({ json: pulse }));
}
