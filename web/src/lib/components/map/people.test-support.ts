import type { MapView, PlacedPerson } from '../../api/generated/models';

export const lisbon: MapView = { id: 1, name: 'Lisbon', west: -10, south: 38, east: -9, north: 39, query: '' };
export const fiji: MapView = { id: 2, name: 'Fiji', west: 170, south: -20, east: 190, north: -14, query: '' };

export function placed(id: number, name: string, longitude: number, latitude: number, extra: Partial<PlacedPerson> = {}): PlacedPerson {
  return { id, display_name: name, longitude, latitude, address: '', organizations: [], pin_source: 'town_center', ...extra };
}
