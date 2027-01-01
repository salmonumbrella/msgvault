import { expect, it } from 'vitest';
import { envelope, person, postalAddress } from '../directory/entity-fixtures.test-support';
import { emptyProfile } from '../directory/profile-fixtures.test-support';
import { comparisonRows, mergeOutcomeLines, suggestKeeper, type SavedSide } from './duplicates';

function side(id: number): SavedSide {
  const profile = emptyProfile(person(id));
  return { ...profile, etag: `"person-${id}-r${profile.person.revision}"`, identities: [] };
}

it('counts linked contacts toward the suggested keeper', () => {
  expect(suggestKeeper(side(9), side(7))).toBe(9);
});

it.each(['A. B.', 'AB', 'A B'])('prefers a name over initials %s on a tie', initials => {
  const a = side(7), b = side(9);
  a.person.display_name = initials;
  b.person.participant_ids = [];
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

it('folds matching saved and linked addresses and prefers more shown values, then lower ID', () => {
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
  expect(suggestKeeper(a, b)).toBe(9);
  const lines = mergeOutcomeLines(b, a);
  expect(lines.slice(0, 2)).toEqual(["Synthetic One's name stays.", 'Adds 1 address and 1 linked contact.']);
  expect(lines.join(' ')).toContain('pins are not kept');
  expect(lines.join(' ')).not.toMatch(/split|undo/i);
});
