<script lang="ts">
  import { Disclosure } from '@kenn-io/kit-ui';
  import type { Snippet } from 'svelte';
  import type { PersonImport } from '../../api/generated/models';
  import { entryReason, leftOutText, reportLines, type ReportLine } from '../../people/contact-import';
  import InlineNotice from '../common/InlineNotice.svelte';

  let {
    report,
    named = false,
    publishers = undefined,
    children = undefined,
  }: {
    report: PersonImport;
    /** The report lists every new and matched entry, so those lines open to names. */
    named?: boolean;
    /** Set before a save: the books that publish everyone saved, or null when they couldn't be read. */
    publishers?: string[] | null;
    /** Notes about the file, before the publish warnings. */
    children?: Snippet;
  } = $props();

  function entriesFor(key: ReportLine['key']) {
    if (!named && (key === 'created' || key === 'matched')) return [];
    // The new-people line counts those with past conversations too.
    return report.entries?.filter((entry) => entry.outcome === key || (key === 'created' && entry.outcome === 'with_history')) ?? [];
  }
</script>

<div class="lines">
  {#each reportLines(report.counts, report.left_out) as line (line.key)}
    {@const entries = entriesFor(line.key)}
    {#if line.key === 'left_out'}
      <Disclosure variant="plain" title={line.text}>
        <ul>
          {#each report.left_out as item (`${item.kind} ${item.reason}`)}<li>{leftOutText(item)}</li>{/each}
        </ul>
      </Disclosure>
    {:else if entries.length > 0}
      <Disclosure variant="plain" title={line.text}>
        <ul>
          {#each entries as entry (entry.ordinal)}
            <li>{entry.name || `Entry ${entry.ordinal}`}{entry.error ? `: ${entryReason(entry.error)}` : ''}</li>
          {/each}
        </ul>
      </Disclosure>
    {:else}
      <p>{line.text}</p>
    {/if}
  {/each}
</div>
{#if report.counts.review > 0}
  <p class="note">Contacts to review may be saved as separate people. They aren't included in the new people count.</p>
{/if}
{@render children?.()}
{#if publishers === null}
  <InlineNotice tone="warning" message="Couldn't check your address books. If one is set to publish everyone, new people from this file may be published too." />
{:else}
  {#each publishers ?? [] as name, index (index)}
    <InlineNotice tone="warning" message={`${name} is set to publish everyone you save. New people from this file can be published there when it syncs.`} />
  {/each}
{/if}

<style>
  .lines {
    display: flex;
    flex-direction: column;
    gap: var(--space-3);
    min-width: 0;
  }
  /* A line with nothing to open reads as the others' titles do. */
  .lines > p {
    padding: var(--space-2) 0;
    color: var(--text-primary);
    font-size: var(--font-size-sm);
    font-weight: var(--font-weight-medium);
  }
  /* Beside a line that opens, it starts where that line's title does, past the chevron. */
  .lines:has(:global(.kit-disclosure)) > p {
    padding-left: calc(14px + var(--space-3));
  }
  p {
    margin: 0;
    overflow-wrap: anywhere;
    text-wrap: pretty;
  }
  ul {
    margin: 0;
    padding-left: var(--space-6);
    overflow-wrap: anywhere;
    text-wrap: pretty;
  }
  .note {
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }
</style>
