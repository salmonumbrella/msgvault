import { expect, it } from 'vitest';
import { envelope, postalAddress } from '../directory/entity-fixtures.test-support';
import { geoURI, townText, withPin } from './pin-edit';

it('writes latitude first with six decimal places', () => {
  expect(geoURI({ lng: -179, lat: 38.8029127 })).toBe('geo:38.802913,-179.000000');
  expect(geoURI({ lng: 179, lat: 1e-8 })).toBe('geo:0.000000,179.000000');
});

it('replaces only the selected address and keeps its order and vCard identity', () => {
  const fields = {
    address_kind: 'postal',
    post_office_box: 'Box 1',
    extended_address: 'Unit A',
    extended_components: '[]',
    street_address: '12 Example Road',
    locality: 'Lisbon',
    region: 'Lisbon',
    postal_code: '1100',
    country_name: 'Portugal',
    country_code: 'PT',
    free_text: '12 Example Road, Lisbon',
    label: 'Home',
    timezone: 'Europe/Lisbon',
    place_uri: 'https://example.org/place',
    original_value: ';;12 Example Road;Lisbon;Lisbon;1100;Portugal',
  };
  const metadata = {
    ordinal: 0,
    pref: 1,
    type_label: 'Home',
    type_tokens: ['home'],
    vcard: { property: 'ADR', group: 'item1', pid: ['1.2'] },
    source_ref: 'card-1',
    source_resource_uid: 'resource-1',
    active_from: '2025-01-01T00:00:00Z',
    active_until: '2026-01-01T00:00:00Z',
  };
  const address = postalAddress(fields.street_address, {
    ...fields,
    geo_uri: 'geo:1,2',
    envelope: envelope(7, { ...metadata, source: 'carddav_import', confidence: 0.8, superseded_at: '2026-01-01T00:00:00Z' }),
  });
  const replacement = { ...fields, envelope: { ...metadata, source: 'user' } };
  expect(withPin(address, 'geo:3,4')).toStrictEqual({
    addresses: { supersede: [7], add: [{ ...replacement, geo_uri: 'geo:3,4' }] },
  });
  expect(withPin(address)).toStrictEqual({
    addresses: { supersede: [7], add: [replacement] },
  });
  expect(address.geo_uri).toBe('geo:1,2');
});

it.each(['extraction', 'enrichment'])('keeps the source and confidence of an address from %s', (source) => {
  const address = postalAddress('12 Example Road', { envelope: envelope(7, { source, confidence: 0.8 }) });
  expect(withPin(address, 'geo:3,4').addresses?.add?.[0]?.envelope).toMatchObject({ source, confidence: 0.8 });
});

it.each([
  ['12 Example Road, Lisbon', 'Lisbon'],
  ['12 Road, 1100 Lisbon', 'Lisbon'],
  ['Marbella, Málaga, Spain', 'Marbella, Málaga, Spain'],
  ['12 Road\nOld Town, Marbella, Málaga, Spain', 'Marbella, Málaga, Spain'],
])('suggests the town from %s', (address, town) => {
  expect(townText(address)).toBe(town);
});
