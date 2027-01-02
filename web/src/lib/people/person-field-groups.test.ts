import { describe, expect, it } from 'vitest';
import { envelope, postalAddress } from '../directory/entity-fixtures.test-support';
import { daysUntilNext, labelPatch, primaryPatch, typeLabel } from './person-field-groups';
import { point } from './person-header-fixtures.test-support';

const metadata = {
  ordinal: 4, pref: 2, type_label: 'Clinic', type_tokens: ['VOICE', 'WORK', 'FAX'],
  vcard: { property: 'TEL', group: 'item1' }, active_from: '2026-01-01T00:00:00Z',
};
const phone = {
  ...point('phone', '+15550100', 'tel:+15550100'),
  service_slug: 'signal', scope_kind: 'workspace', scope_value: 'example',
  envelope: envelope(1, { ...metadata, source: 'carddav_import', source_ref: 'card', source_resource_uid: 'uid', confidence: 0.9 }),
};

describe('typeLabel', () => {
  it('prefers the custom label', () => {
    expect(typeLabel(phone.envelope)).toBe('Clinic');
  });

  it.each([
    [['CELL'], 'mobile'],
    [['INTERNET', 'WORK'], 'work'],
    [['pref', 'VOICE'], null],
  ] as const)('reads %j as %s', (type_tokens, label) => {
    expect(typeLabel(envelope(1, { type_tokens }))).toBe(label);
  });
});

describe('labelPatch', () => {
  it.each(['FAX', 'PAGER', 'VIDEO', 'TEXT', 'TEXTPHONE'])('keeps %s before the label', (capability) => {
    const record = { ...phone, envelope: envelope(1, { type_tokens: [capability, 'WORK'] }) };
    expect(typeLabel(record.envelope)).toBe('work');
    expect(labelPatch('contact_points', record, 'home').contact_points?.add?.[0]?.envelope.type_tokens).toEqual([capability, 'home']);
  });

  it('keeps the mobile token a custom label hides', () => {
    const record = { ...phone, envelope: envelope(1, { type_label: 'Clinic', type_tokens: ['CELL'] }) };
    expect(labelPatch('contact_points', record, 'work').contact_points?.add?.[0]?.envelope.type_tokens).toEqual(['work', 'CELL']);
  });

  it.each([
    [metadata.type_tokens, ['cell', 'VOICE', 'WORK', 'FAX']],
    [['WORK', 'CELL'], ['cell', 'WORK']],
  ])('replaces the custom label and keeps one mobile token for %j', (type_tokens, expected) => {
    const record = { ...phone, envelope: { ...phone.envelope, type_tokens } };
    expect(labelPatch('contact_points', record, 'mobile')).toEqual({
      contact_points: {
        supersede: [1],
        add: [{
          address_kind: 'phone', original_value: '+15550100', uri: 'tel:+15550100',
          service_slug: 'signal', scope_kind: 'workspace', scope_value: 'example',
          envelope: { ...metadata, source: 'user', type_label: undefined, type_tokens: expected },
        }],
      },
    });
    expect(metadata.type_tokens).toEqual(['VOICE', 'WORK', 'FAX']);
  });

  it('keeps the postal label and time zone when adding a type token', () => {
    const address = postalAddress('1 Example St', { label: 'Front desk', timezone: 'America/Chicago' });
    expect(labelPatch('addresses', address, 'work').addresses?.add).toEqual([{
      address_kind: 'postal', original_value: '1 Example St', street_address: '1 Example St',
      label: 'Front desk', timezone: 'America/Chicago', envelope: { source: 'user', ordinal: 0, type_tokens: ['work'] },
    }]);
  });
});

describe('primaryPatch', () => {
  it('keeps the custom label when no value has preference 1', () => {
    const patch = primaryPatch('contact_points', phone, [point('phone', '+15550102', undefined, 2), phone]);
    expect(patch.contact_points?.supersede).toEqual([1]);
    expect(patch.contact_points?.add?.[0]?.envelope).toEqual({ ...metadata, source: 'user', pref: 1 });
  });

  it('clears every other preference 1 and leaves lower priorities alone', () => {
    const rows = [1, 1, 2, 3].map((pref, i) => postalAddress(undefined, { envelope: envelope(i + 1, { pref }) }));
    const patch = primaryPatch('addresses', rows[3]!, rows);
    expect(patch.addresses?.supersede).toEqual([4, 1, 2]);
    expect(patch.addresses?.add?.map(row => row.envelope.pref)).toEqual([1, undefined, undefined]);
  });
});

describe('daysUntilNext', () => {
  it.each([
    [{ month: 10, day: 28 }, '2026-10-13', 15],
    [{ year: 1984, month: 10, day: 13 }, '2026-10-13', 0],
    [{ month: 2, day: 29 }, '2027-02-20', 8],
    [{ month: 2, day: 29 }, '2028-02-20', 9],
    [{ month: 1, day: 1 }, '2026-12-31', 1],
    [{ year: 1990 }, '2026-10-13', null],
  ] as const)('counts to %j from %s', (date, today, days) => {
    expect(daysUntilNext(date, new Date(`${today}T12:00:00`))).toBe(days);
  });
});
