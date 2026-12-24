<script lang="ts">
  import type { Summary } from '../../api/generated/models';
  import { formatBytes } from '../../util/format';

  let { summary }: { summary: Summary } = $props();
</script>

<span class="muted">
  {formatBytes(summary.total_size_bytes)}{summary.date_range?.[0] ? ` · ${summary.date_range[0].slice(0, 10)} to ${summary.date_range[1]?.slice(0, 10)}` : ''}
</span>
{#if summary.top_senders?.length}
  <ul class="senders">
    {#each summary.top_senders as sender (sender.sender)}
      <li><span class="address">{sender.sender}</span><span class="muted count">{sender.count.toLocaleString()}</span></li>
    {/each}
  </ul>
{/if}

<style>
  .muted {
    margin: 0;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }
  .senders {
    display: grid;
    gap: var(--label-gap);
    margin: 0;
    padding: 0;
    list-style: none;
    font-size: var(--font-size-sm);
  }
  .senders li {
    display: flex;
    justify-content: space-between;
    gap: var(--control-gap);
  }
  .address {
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .count {
    flex: none;
  }
</style>
