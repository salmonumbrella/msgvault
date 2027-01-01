import { vi } from 'vitest';
import type { PersonContactPoint } from '../api/generated/models';
import { envelope } from '../directory/entity-fixtures.test-support';

export function frequencyDefinition(slug = 'contact_frequency') {
  return {
    id: 3, slug, universal_id: '34b52841-dcf5-40c6-a24e-628b049e85b2', value_type: 'integer', cardinality: 'single',
    is_active: true, api_mutable: true, ui_creatable: true, ui_editable: true, options: { unit: 'days' },
  };
}

export function point(address_kind: string, original_value: string, uri?: string, id = 1): PersonContactPoint {
  return {
    person_id: 7, envelope: envelope(id), address_kind, original_value, uri,
    identity_key: original_value, normalized_value: original_value, normalization: 'exact', normalization_version: 1,
  };
}

export function photo(id: number, pref = 1) {
  return { person_id: 7, envelope: envelope(id, { pref, ordinal: id + 2 }), media_kind: 'photo', has_data: true, original_value: '' };
}

/**
 * jsdom decodes and draws nothing. The fake decodes every file to the given size and "encodes" a canvas
 * as its own dimensions, so a test can read what would be sent. Undo with unstubAllGlobals and restoreAllMocks.
 */
export function fakeImageCodec(width: number, height: number) {
  const decode = vi.fn(async () => ({ width, height, close: () => undefined }));
  vi.stubGlobal('createImageBitmap', decode);
  const drawImage = vi.fn();
  const getImageData = () => ({ data: new Uint8ClampedArray([0, 0, 0, 255]) });
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockImplementation(function (this: HTMLCanvasElement) {
    return { canvas: this, drawImage, getImageData } as unknown as ReturnType<HTMLCanvasElement['getContext']>;
  });
  vi.spyOn(HTMLCanvasElement.prototype, 'toDataURL').mockImplementation(function (this: HTMLCanvasElement, type) {
    return `data:${type};base64,${btoa(`${this.width}x${this.height}`)}`;
  });
  return { decode, drawImage };
}
