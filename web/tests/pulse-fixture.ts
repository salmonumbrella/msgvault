import type { Page } from '@playwright/test';
import type { PulseResponse, TimelineEntry, TimelineResult } from '../src/lib/api/generated/models';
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
  streak: 12,
  activity: [
    { date: '2026-12-01', email: 1, chat: 0, meeting: 0, other: 0 },
    { date: '2026-12-30', email: 2, chat: 3, meeting: 1, other: 0 },
    { date: '2026-12-31', email: 1, chat: 0, meeting: 0, other: 0 },
  ],
  dates: [
    { person_id: 9, display_name: 'Morgan Sample', date_kind: 'birthday', on: '2027-01-02', days_until: 1 },
    { person_id: 10, display_name: 'Jordan Sample', date_kind: 'anniversary', on: '2027-01-08', days_until: 7 },
    { person_id: 11, display_name: 'Casey Sample', date_kind: 'birthday', on: '2027-01-11', days_until: 10 },
  ],
  people,
  cadence_coverage: { total: 6, no_list: 2, scheduled: 4, overdue: 2, unknown: 0 },
};

function meeting(id: number, time: string, title: string): TimelineEntry {
  const ref = `evt:${id}@${time.slice(0, 10).replaceAll('-', '')}`;
  return {
    kind: 'meeting', ref, anchor_ref: ref, time,
    meeting: { all_day: false, start: time, untrusted_text: { text: title }, attendees: [{ person_id: 7, name: 'Alex Example', address: 'alex@example.test' }] },
    open: [{ tool: 'get_meeting_record', args: { ref } }],
  };
}

export const timeline: TimelineResult = {
  mode: 'day', now: '2027-01-01T08:00:00Z', timezone: 'UTC', timezone_is_default: false,
  window: { from: '2027-01-01', to: '2027-01-01' },
  upcoming: [
    meeting(21, '2027-01-01T15:00:00Z', 'Harbor survey planning'),
    // A long unbroken title has to wrap too.
    meeting(22, '2027-01-02T09:30:00Z', 'Quarterlyharborsurveyplanningandbudgetreconciliationworkingsession'),
  ],
};

/** Mocks the daemon for the Pulse workspace and the pages it opens. */
export async function installPulse(page: Page): Promise<void> {
  await stubShell(page);
  await page.route('**/api/v1/people/directory**', (route) => route.fulfill({ json: { people } }));
  await page.route('**/api/v1/pulse', (route) => route.fulfill({ json: pulse }));
  await page.route('**/api/v1/timeline**', (route) => route.fulfill({ json: timeline }));
  // With a source, Messages shows the opened message rather than first-run setup.
  await page.route('**/api/v1/sources/status', (route) => route.fulfill({ json: { sources: [
    { id: 1, source_type: 'gmail', identifier: 'archive@example.com', display_name: 'Archive', message_count: 1 },
  ] } }));
  await page.route('**/api/v1/messages/21', (route) => route.fulfill({ json: {
    id: 21, conversation_id: 5, message_type: 'calendar_event', subject: 'Harbor survey planning', snippet: '',
    sent_at: '2027-01-01T15:00:00Z', size_bytes: 0,
  } }));
  await page.route('**/api/v1/relationships', (route) => route.fulfill({
    json: { rows: [], total_count: 0, cache_revision: 'pulse', identity_revision: 1 },
  }));
}
