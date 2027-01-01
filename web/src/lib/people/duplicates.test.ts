import { expect, it } from 'vitest';
import { envelope, person, postalAddress } from '../directory/entity-fixtures.test-support';
import { emptyProfile } from '../directory/profile-fixtures.test-support';
import { comparisonRows, mergeOutcomeLines, suggestKeeper, type SavedSide } from './duplicates';

function side(id: number): SavedSide {
  const profile = emptyProfile(person(id));
  return { ...profile, etag: `"person-${id}-r${profile.person.revision}"`, identities: [] };
}

it('keeps case-sensitive URL paths distinct in the comparison and preview', () => {
  const a = side(7), b = side(9);
  for (const [profile, value] of [[a, 'https://example.com/Ada'], [b, 'https://example.com/ada']] as const) {
    profile.contact_points.push({ address_kind: 'url', original_value: value, normalized_value: value, identity_key: value,
      normalization: 'none', normalization_version: 1, person_id: profile.person.id, envelope: envelope(profile.person.id) });
  }
  expect(comparisonRows(a, b).find(row => row.key === 'other')?.same).toBe(false);
  expect(mergeOutcomeLines(a, b)[1]).toContain('1 other contact');
});

it('shows and compares extensions on the same saved number', () => {
  const a = side(7), b = side(9), number = '+12025550100';
  for (const [profile, ext] of [[a, '42'], [b, '43']] as const) {
    profile.contact_points.push({ address_kind: 'phone', original_value: number, normalized_value: number,
      uri: `tel:${number};ext=${ext}`, identity_key: number, normalization: 'phone_e164',
      normalization_version: 1, person_id: profile.person.id, envelope: envelope(profile.person.id) });
  }
  expect(comparisonRows(a, b).find(row => row.key === 'phone')).toMatchObject({
    same: false, left: [`${number} ext. 42`], right: [`${number} ext. 43`],
  });
});

it('prefers two linked contacts over one despite the higher person ID', () => {
  const a = side(7), b = side(9);
  a.person.participant_ids = [1];
  b.person.participant_ids = [2, 3];
  expect(suggestKeeper(a, b)).toBe(9);
});

it.each(['A. B.', 'AB', 'A B'])('ties a name with initials %s and one linked contact', initials => {
  const a = side(7), b = side(9);
  a.person.display_name = initials;
  a.person.participant_ids = [1];
  b.person.participant_ids = [];
  expect(suggestKeeper(a, b)).toBe(7);
  a.person.participant_ids = [];
  expect(suggestKeeper(a, b)).toBe(9);
});

it.each(['service_slug', 'scope_kind', 'scope_value'])('distinguishes handles by %s', field => {
  const a = side(7), b = side(9);
  const point = { address_kind: 'handle', original_value: 'example', normalized_value: 'example', identity_key: 'example',
    normalization: 'by_address_kind', normalization_version: 1, person_id: 7, envelope: envelope(1) };
  a.contact_points = [{ ...point, [field]: 'first' }];
  b.contact_points = [{ ...point, [field]: 'second' }];
  expect(comparisonRows(a, b).find(row => row.key === 'other')).toMatchObject({
    same: false, left: [expect.stringContaining('first')], right: [expect.stringContaining('second')],
  });
});

it('folds matching saved and linked addresses and weights saved contact points above linked addresses', () => {
  const a = side(9), b = side(7);
  b.person.participant_ids = [1];
  a.identities = [{ kind: 'email', value: 'Ada@example.com', supported: true }, { kind: 'phone', value: '+1 (202) 555-0100', supported: false }];
  b.contact_points = ['ada@example.com', '+12025550100'].map((value, i) => ({
    address_kind: i ? 'phone' : 'email', original_value: value, normalized_value: value, identity_key: value,
    normalization: 'by_address_kind', normalization_version: 1, person_id: 7, envelope: envelope(i + 1),
  }));
  expect(comparisonRows(a, b).map(row => [row.key, row.same])).toEqual([['name', false], ['email', true], ['phone', true]]);
  expect(suggestKeeper(a, b)).toBe(7);
  a.addresses.push(postalAddress());
  expect(suggestKeeper(a, b)).toBe(7);
  const lines = mergeOutcomeLines(b, a);
  expect(lines.slice(0, 2)).toEqual([
    "Synthetic One's name stays. The other person's saved names and photos carry over.",
    'Adds 1 address and 1 linked contact.',
  ]);
  expect(lines.slice(-2)).toEqual([
    'If either person is tracked or enrolled in briefs, Synthetic One will be too.',
    "Approvals to send to the other person end, and so does Synthetic One's all-routes approval. Draft-only limits stay.",
  ]);
  expect(lines.join(' ')).toContain('pins are not kept');
  expect(lines.join(' ')).not.toMatch(/split|undo/i);
});

it('ties one contact point with an address and date, then counts the category', () => {
  const a = side(7), b = side(9);
  b.person.participant_ids = [];
  a.contact_points.push({ address_kind: 'email', original_value: 'a@example.com', normalized_value: 'a@example.com',
    identity_key: 'a@example.com', normalization: 'by_address_kind', normalization_version: 1, person_id: 7, envelope: envelope(1) });
  b.addresses.push(postalAddress());
  b.dates.push({ date: { year: 2000 }, date_kind: 'birthday', original_value: '2000', person_id: 9, envelope: envelope(2) });
  expect(suggestKeeper(a, b)).toBe(7);
  b.categories.push({ original_value: 'Work', normalized_value: 'work', person_id: 9, envelope: envelope(3) });
  expect(suggestKeeper(a, b)).toBe(9);
});
