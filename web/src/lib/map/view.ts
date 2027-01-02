import type { PlacedPerson } from '../api/generated/models/placedPerson';
import { formatRelativeTime } from '../util/format';

type Point = Pick<PlacedPerson, 'longitude' | 'latitude'>;
export type Bounds = [west: number, south: number, east: number, north: number];
/** A saved view: where the map was centered and how far it was zoomed in. */
export type Camera = [longitude: number, latitude: number, zoom: number];

// Shift both edges together so a view across the date line keeps its width.
export function storedArea([west, south, east, north]: Bounds) {
  const shift = 360 * Math.floor((west + 180) / 360);
  return { west: west - shift, south, east: east - shift, north };
}

// Slide a window over two copies of the world so a group can straddle 180°.
// Break ties by longitude span, then take latitude limits only for the winner.
export function frame(points: readonly Point[], degrees: number): Bounds | null {
  if (!points.length) return null;
  const sorted = [...points].sort((a, b) => a.longitude - b.longitude);
  const n = sorted.length;
  const longitude = (i: number) => sorted[i % n].longitude + (i >= n ? 360 : 0);
  let start = 0;
  let count = 1;
  let width = 0;
  for (let left = 0, right = 0; left < n; left++) {
    right = Math.max(left, right);
    while (right + 1 < left + n && longitude(right + 1) - longitude(left) <= degrees) right++;
    const size = right - left + 1;
    const span = longitude(right) - longitude(left);
    if (size > count || (size === count && span < width)) {
      start = left;
      count = size;
      width = span;
    }
  }
  let south = sorted[start].latitude;
  let north = south;
  for (let i = start + 1; i < start + count; i++) {
    south = Math.min(south, sorted[i % n].latitude);
    north = Math.max(north, sorted[i % n].latitude);
  }
  return [longitude(start), south, longitude(start + count - 1), north];
}

// MapLibre returns unwrapped bounds, e.g. 170 to 190 or -190 to -170.
export function inView(point: Point, [west, south, east, north]: Bounds): boolean {
  const lon = point.longitude + 360 * Math.ceil((west - point.longitude) / 360);
  return lon <= east && point.latitude >= south && point.latitude <= north;
}

export function listOrder(a: PlacedPerson, b: PlacedPerson): number {
  return Number(b.days_overdue != null) - Number(a.days_overdue != null)
    || a.display_name.localeCompare(b.display_name) || a.id - b.id;
}

export function urgentFact(person: PlacedPerson, now?: Date): string {
  const days = person.days_overdue;
  if (days === 0) return 'Overdue by less than a day';
  if (days != null) return `Overdue by ${days} ${days === 1 ? 'day' : 'days'}`;
  return person.last_contact_at ? `Last contact ${formatRelativeTime(person.last_contact_at, now)}` : 'No contact yet';
}

/** The place a person's card names. */
export function placeName(person: PlacedPerson): string {
  return person.matched_place || person.address || `${person.latitude}, ${person.longitude}`;
}
