import type { PersonAddress } from '../api/generated/models/personAddress';
import type { PersonProfilePatchRequest } from '../api/generated/models/personProfilePatchRequest';

export function geoURI(point: { lng: number; lat: number }): string {
  return `geo:${point.lat.toFixed(6)},${point.lng.toFixed(6)}`;
}

export function withPin(address: PersonAddress, geo?: string): PersonProfilePatchRequest {
  const { person_id, envelope, geo_uri, ...fields } = address;
  const { id, created_at, updated_at, superseded_at, confidence, ...metadata } = envelope;
  const inferred = metadata.source === 'extraction' || metadata.source === 'enrichment';
  return {
    addresses: {
      supersede: [id],
      add: [{ ...fields, ...(geo && { geo_uri: geo }), envelope: inferred ? { ...metadata, confidence } : { ...metadata, source: 'user' } }],
    },
  };
}

export function townText(address: string): string {
  const parts = address
    .split(/[,\r\n]+/)
    .map((part) => part.trim())
    .filter(Boolean);
  if (parts.length > 1 && /\d/.test(parts[0])) parts.shift();
  return parts
    .map((part) =>
      part
        .split(/\s+/)
        .filter((word) => !/\d/.test(word))
        .join(' '),
    )
    .filter(Boolean)
    .slice(-3)
    .join(', ');
}
