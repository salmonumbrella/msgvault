<script lang="ts">
  import type { FeatureCollection } from 'geojson';
  import { Marker, type Map as MapLibreMap } from 'maplibre-gl';
  import MapCanvas from './MapCanvas.svelte';

  /** Far enough out that coasts or borders, all the map draws, show around an inland town. */
  const ZOOM = 4.5;

  type Point = { lng: number; lat: number };

  interface Props {
    world: FeatureCollection;
    /** The pin's name. */
    label: string;
    /** Where the pin starts; without it the whole world shows, with no pin yet. */
    at: Point | null;
    /** The pin was dragged, moved with the keys or placed by a click. */
    onMove: (point: Point) => void;
    /** The map can't be shown, and why. */
    onUnavailable: (reason: string) => void;
  }

  let { world, label, at, onMove, onUnavailable }: Props = $props();
  let map: MapLibreMap | undefined;
  let marker: Marker | undefined;
  let dragged = false;

  function put(point: Point): void {
    if (marker) {
      marker.setLngLat(point);
      return;
    }
    // MapLibre's own pin takes focus and moves with the arrow keys. A custom element would not.
    marker = new Marker({ draggable: true, color: 'var(--accent-blue)' }).setLngLat(point);
    marker.getElement().setAttribute('aria-label', label);
    marker.on('drag', () => { dragged = true; onMove(marker!.getLngLat().wrap()); });
    marker.on('dragend', () => {
      const moved = marker!.getLngLat();
      const pin = marker!.getElement().getBoundingClientRect();
      const view = map!.getContainer().getBoundingClientRect();
      if (pin.left < view.left || pin.right > view.right || pin.top < view.top || pin.bottom > view.bottom) map!.panTo(moved);
    });
    marker.addTo(map!);
  }

  function ready(instance: MapLibreMap): void {
    map = instance;
    // The page's own map is behind the dialog, and two landmarks can't share a name.
    instance.getCanvas().setAttribute('aria-label', 'Map for the pin');
    if (at) put(at);
    // A drag that ends where it began reaches the map as a click too, which would jump the pin to the pointer.
    instance.on('mousedown', () => { dragged = false; });
    instance.on('click', (event) => {
      if (dragged || marker?.getElement().contains(event.originalEvent.target as Node)) return;
      put(event.lngLat);
      // So the arrow keys move the pin from here, not the map.
      marker!.getElement().focus({ preventScroll: true });
      onMove(event.lngLat.wrap());
    });
  }

  /** Puts the pin here and centers the map on it. */
  export function place(point: Point): void {
    if (!map) return;
    put(point);
    map.easeTo({ center: point, zoom: Math.max(map.getZoom(), ZOOM) });
  }
</script>

<div class="pin-map">
  <MapCanvas {world} people={[]} framed={[]} camera={at ? [at.lng, at.lat, ZOOM] : null} ringID={null}
    onMove={() => {}} onOpenPerson={() => {}} onReady={ready}
    onUnsupported={() => onUnavailable("This browser can't draw the map, which needs WebGL.")}
    onFailed={() => onUnavailable('The map could not be drawn.')} />
</div>

<style>
  .pin-map {
    display: flex;
    height: clamp(180px, 40svh, 320px);
    flex: none;
    overflow: hidden;
    border: 1px solid var(--border-default);
    border-radius: var(--radius-md);
  }

  .pin-map :global(.maplibregl-marker:focus-visible) {
    border-radius: var(--radius-sm);
    outline: var(--focus-ring);
    outline-offset: 2px;
  }
</style>
