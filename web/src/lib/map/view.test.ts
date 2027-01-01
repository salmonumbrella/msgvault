import { describe, expect, it } from 'vitest';
import type { PlacedPerson } from '../api/generated/models/placedPerson';
import { frame, inView, listOrder, placeName, storedArea, urgentFact } from './view';

const point = (longitude: number, latitude: number) => ({ longitude, latitude });

describe('map bounds', () => {
  it('stores Lisbon unchanged and both copies of Fiji as the same unwrapped area', () => {
    expect(storedArea([-10, 38, -9, 39])).toEqual({ west: -10, south: 38, east: -9, north: 39 });
    const fiji = { west: 170, south: -20, east: 190, north: -14 };
    expect(storedArea([170, -20, 190, -14])).toEqual(fiji);
    expect(storedArea([-190, -20, -170, -14])).toEqual(fiji);
    expect(storedArea([540, -20, 550, -14]).west).toBe(-180);
  });

  it('frames Europe without the Oregon outlier and chooses the tightest equal-sized group', () => {
    const europe = [point(-9, 39), point(2, 49), point(13, 52)];
    expect(frame([point(-123, 45), ...europe], 60)).toEqual([-9, 39, 13, 52]);
    expect(frame([...europe, point(14, 48)], 11)).toEqual([13, 48, 14, 52]);
    expect(frame([], 360)).toBeNull();
  });

  it('counts everyone at one point and never counts a second copy of the world', () => {
    const town = point(2, 49);
    expect(frame([point(-9, 39), town, town], 0)).toEqual([2, 49, 2, 49]);
    expect(frame([town], 360)).toEqual([2, 49, 2, 49]);
  });

  it('fits Fiji and Samoa across the date line and checks either copy of the view', () => {
    const fiji = point(178, -18);
    const samoa = point(-172, -14);
    expect(frame([fiji, samoa, point(0, 50)], 10)).toEqual([178, -18, 188, -14]);
    expect(frame([fiji, samoa], 360)).toEqual([178, -18, 188, -14]);
    expect(inView(samoa, [170, -20, 190, -14])).toBe(true);
    expect(inView(fiji, [-190, -20, -170, -14])).toBe(true);
    expect(inView(fiji, [170, -17, 190, 0])).toBe(false);
    expect(inView(point(0, -15), [170, -20, 190, 0])).toBe(false);
  });
});

const person: PlacedPerson = {
  id: 1, display_name: 'Alex', address: 'Lisbon', organizations: [], pin_source: 'town_center', ...point(-9, 39)
};

it('names a place by its coordinates when the address has no words', () => {
  expect(placeName(person)).toBe('Lisbon');
  expect(placeName({ ...person, address: '' })).toBe('39, -9');
});

it('lists overdue people first and sorts each set by name', () => {
  const people = [
    person, { ...person, id: 2, display_name: 'Zoë', days_overdue: 12 },
    { ...person, id: 3, display_name: 'Sam', days_overdue: 0 }
  ];
  expect(people.sort(listOrder).map((p) => p.id)).toEqual([3, 2, 1]);
});

it('shows only the most urgent contact fact', () => {
  const contacted = { ...person, last_contact_at: '2026-07-01T12:00:00Z' };
  expect(urgentFact(person)).toBe('No contact yet');
  expect(urgentFact(contacted, new Date('2026-07-22T12:00:00Z'))).toBe('Last contact 21 days ago');
  expect(urgentFact({ ...contacted, days_overdue: 0 })).toBe('Overdue by less than a day');
  expect(urgentFact({ ...contacted, days_overdue: 1 })).toBe('Overdue by 1 day');
  expect(urgentFact({ ...contacted, days_overdue: 12 })).toBe('Overdue by 12 days');
});
