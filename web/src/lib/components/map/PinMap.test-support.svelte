<script lang="ts">
  // Stands in for PinMap, which needs WebGL: buttons move the pin, and it records where it was sent.
  import type { ComponentProps } from 'svelte';
  import type PinMap from './PinMap.svelte';

  let { label, at, onMove, onUnavailable }: ComponentProps<typeof PinMap> = $props();
  let asked = $state('');

  export function place(point: { lng: number; lat: number }): void { asked = `place ${point.lng},${point.lat}`; }
</script>

<section aria-label={label} data-at={JSON.stringify(at)}>
  <output>{asked}</output>
  <button onclick={() => onMove({ lng: -9.4, lat: 38.8 })}>Drag the pin</button>
  <button onclick={() => onMove(at!)}>Put the pin back</button>
  <button onclick={() => onUnavailable("This browser can't draw the map, which needs WebGL.")}>Lose the pin map</button>
</section>
