<script lang="ts">
  // Stands in for MapCanvas, which needs WebGL: it reports views and records what the page asks of it.
  import { onMount, untrack, type ComponentProps } from 'svelte';
  import type MapCanvas from './MapCanvas.svelte';

  let { people, camera, onMove, onOpenPerson, onUnsupported, onFailed }: ComponentProps<typeof MapCanvas> = $props();
  const openedAt = untrack(() => camera);
  let asked = $state('');

  export function show(id: number): void { asked = `show ${id}`; }
  export function fit(shown = people): void { asked = `fit ${shown.map((person) => person.id).join(',')}`; }

  export function showArea(area: number[], animate = true): void {
    asked = `area ${area.join(',')}${animate ? '' : ' at once'}`;
  }

  export function visibleArea(): [number, number, number, number] {
    return [-10, 35, -8, 42];
  }

  onMount(() => onMove([-180, -85.051129, 180, 85.051129], [0, 20, 1]));
</script>

<section aria-label="World map" data-camera={JSON.stringify(openedAt)}>
  <output>{asked}</output>
  <button onclick={() => onMove([-10, 35, -8, 42], [-9, 38.7, 6])}>Look at Lisbon</button>
  <button onclick={() => onMove([-40, 0, -30, 10], [-35, 5, 6])}>Look at open sea</button>
  <button onclick={() => onOpenPerson(1)}>Open from the map</button>
  <button onclick={onUnsupported}>Lose WebGL</button>
  <button onclick={onFailed}>Break the map</button>
</section>
