import type { PlacedPerson } from '../../api/generated/models';

export function placed(id: number, name: string, longitude: number, latitude: number, extra: Partial<PlacedPerson> = {}): PlacedPerson {
  return { id, display_name: name, longitude, latitude, address: '', organizations: [], pin_source: 'town_center', ...extra };
}
