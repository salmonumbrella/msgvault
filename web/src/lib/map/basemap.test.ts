import { describe, expect, it } from 'vitest';
import { basemapLayers } from './basemap';

describe('basemapLayers', () => {
  // A theme switch repaints the layers in place, which a package update must not break.
  it('matches light and dark layer for layer, without a background', () => {
    const shape = (scheme: 'light' | 'dark') =>
      basemapLayers(scheme).map((layer) => [layer.id, layer.type, Object.keys(layer.paint ?? {}).sort()]);
    const light = shape('light');
    expect(light.length).toBeGreaterThan(0);
    expect(shape('dark')).toEqual(light);
    expect(light.map(([, type]) => type)).not.toContain('background');
  });
});
