import { expect, it, vi } from 'vitest';
import type { AttributeDefinition, ContactState } from '../api/generated/models';
import { envelope, person } from '../directory/entity-fixtures.test-support';
import { emptyProfile } from '../directory/profile-fixtures.test-support';
import { cadenceLabel } from '../directory/labels';
import { frequencyDefinition } from './person-header-fixtures.test-support';
import { contactFrequency, deathText, keepInTouch } from './keep-in-touch';

vi.mock('../directory/labels', { spy: true });

const now = new Date('2026-10-13T12:00:00');
const state: ContactState = {
  person_id: 7, computed_at: '', interaction_count: 1, stale: false, cadence_status: 'overdue',
  last_contact_at: '2026-09-28T12:00:00', cadence_due_at: '2026-10-19T12:00:00',
};

it.each([
  ['2026-10-12T09:00:00', 'Reach out: 1 day overdue', 'error', 'danger', 'Overdue · Oct 12'],
  ['2026-10-13T09:00:00', 'Reach out today', 'warning', 'warning', 'Due Oct 13'],
  ['2026-10-15T23:30:00', 'Reach out by Thursday', 'info', 'warning', 'Due Oct 15'],
  ['2026-10-20T23:30:00', 'Reach out by next Tuesday', 'info', 'success', 'Due Oct 20'],
  ['2026-10-21T00:00:00', undefined, undefined, 'success', 'Due Oct 21'],
] as const)('counts local days until %s', (due, text, tone, ringTone, date) => {
  const result = keepInTouch({ ...state, cadence_due_at: new Date(due).toISOString() }, 21, now);
  const cadence = vi.mocked(cadenceLabel).mock.lastCall![0];
  if (tone === 'error') expect(cadence.days_overdue).toBe(1);
  else expect(cadence).not.toHaveProperty('days_overdue');
  expect(result.trigger).toBe('List A');
  expect(result.banner).toEqual(text ? { text, tone } : undefined);
  expect(result.label).toBe(`List A · ${date}, 2026`);
  expect(result.ring).toMatchObject({ label: result.label, tone: ringTone });
});

it('counts seven days across the autumn clock change', () => {
  const result = keepInTouch({ ...state, cadence_due_at: '2026-11-04T12:00:00' }, 45, new Date('2026-10-28T12:00:00'));
  expect(result.banner?.text).toBe('Reach out by next Wednesday');
});

it('measures progress between contact and due instants', () => {
  expect(keepInTouch(state, 21, now).ring).toEqual({ value: 15 / 21, tone: 'success', label: 'List A · Due Oct 19, 2026' });
});

it('omits provisional and unknown dates and ignores dates after stopping', () => {
  expect(keepInTouch({ ...state, stale: true }, 60, now)).toEqual({ trigger: 'List B', label: 'List B · Due date updating' });
  expect(keepInTouch({ ...state, last_contact_at: undefined, cadence_due_at: undefined }, 45, now))
    .toEqual({ trigger: 'Every 45 days', label: 'Every 45 days · Due date unknown' });
  expect(keepInTouch(state, null, now)).toEqual({ trigger: 'Keep in touch', label: 'Keep in touch' });
});

it('finds the frequency group by seed ID even before a value is set', () => {
  const definition = frequencyDefinition('frequency_2') as AttributeDefinition;
  const group = { definition, current: [] };
  const custom = { definition: { ...definition, universal_id: 'custom', slug: 'contact_frequency' }, current: [] };
  const attributes = { person_id: 7, attributes: [custom, group] };
  expect(contactFrequency(attributes)).toBe(group);
  definition.is_active = false;
  expect(contactFrequency(attributes)).toBe(group);
});

it.each([
  [{ year: 2020, month: 3, day: 5 }, '2020-03-05', {}, 'Died ' + new Date(2020, 2, 5).toLocaleDateString(undefined, { month: 'short', day: 'numeric', year: 'numeric' })],
  [{ year: 2020 }, '', {}, 'Died 2020'],
  [{}, 'Spring 2020', {}, 'Died Spring 2020'],
  [{ month: 3, day: 5 }, '--03-05', {}, 'Died --03-05'],
  [{ month: 3, day: 5 }, undefined, {}, 'Died --03-05', '--03-05'],
  [{ year: 2020 }, '', { source: 'carddav_import' }, null],
] as const)('shows only owner-entered death dates: %j %s %j', (date, date_text, overrides, expected, original_value: string = '') => {
  const profile = emptyProfile(person(7));
  profile.dates.push({ person_id: 7, date_kind: 'death', date, date_text, original_value, envelope: envelope(1, overrides) });
  expect(deathText(profile)).toBe(expected);
});
