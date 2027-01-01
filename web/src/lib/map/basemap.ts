import { layers, namedFlavor } from '@protomaps/basemaps';
import { addProtocol, type Map as MapLibreMap } from 'maplibre-gl';
import { Protocol } from 'pmtiles';

type Scheme = 'light' | 'dark';

/** The app's light or dark scheme, as marked on <html>. */
export function colorScheme(): Scheme {
  return document.documentElement.classList.contains('dark') ? 'dark' : 'light';
}

/** The street and name layers. Without their background, the outline shows wherever the map file has nothing. */
export function basemapLayers(scheme: Scheme) {
  return layers('protomaps', namedFlavor(scheme), { lang: 'en' }).filter((layer) => layer.type !== 'background');
}

/** The sea, land and border colors that join the outline to these layers. */
export function outlineColors(scheme: Scheme): string[] {
  const { water, earth, boundaries } = namedFlavor(scheme);
  return [water, earth, boundaries];
}

// Everything the local map reads comes from the daemon.
function root(): string {
  return `${location.origin}/api/v1/map`;
}

/** Adds the daemon's local map under the people, and says in which scheme. */
export function addBasemap(map: MapLibreMap): Scheme {
  const scheme = colorScheme();
  // A protocol remembers a failed read, so each opening of the map gets a new one.
  addProtocol('pmtiles', new Protocol().tile);
  map.setGlyphs(`${root()}/fonts/{fontstack}/{range}.pbf`);
  map.setSprite(`${root()}/sprites/${scheme}`);
  map.addSource('protomaps', { type: 'vector', url: `pmtiles://${root()}/basemap.pmtiles` });
  for (const layer of basemapLayers(scheme)) map.addLayer(layer, 'people');
  return scheme;
}

/** Recolors the local map in place, which keeps the view and the people. */
export function paintBasemap(map: MapLibreMap, scheme: Scheme): void {
  for (const layer of basemapLayers(scheme)) {
    for (const [property, value] of Object.entries(layer.paint ?? {})) {
      map.setPaintProperty(layer.id, property as Parameters<MapLibreMap['setPaintProperty']>[1], value);
    }
  }
  map.setSprite(`${root()}/sprites/${scheme}`);
}
