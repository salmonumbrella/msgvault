<script lang="ts">
  import type { AskSegment } from '../../api/generated/models';

  let { segments }: { segments: AskSegment[] } = $props();
</script>

{#each segments as segment}{#if segment.match}<mark>{segment.text}</mark>{:else}{segment.text}{/if}{/each}

<style>
  mark {
    background: color-mix(in srgb, var(--accent-blue) 22%, transparent);
    color: var(--text-primary);
    font-weight: var(--font-weight-semibold);
    border-radius: var(--radius-sm);
  }
</style>
