<script lang="ts">
  import { EmptyState } from '@kenn-io/kit-ui';
  import { onDestroy, onMount } from 'svelte';
  import type { APIClient } from '../../api/client';
  import { listRecentPersonMerges } from '../../api/generated/api/api';
  import type { PersonMergeSummary } from '../../api/generated/models';
  import { MERGE_DAYS, mergeDay, mergeRowMeta, mergeSentence, mergeSummaryRow, workspaceLabels } from '../../directory/merge-labels';
  import type { PersonSplitCommittedContext } from '../../directory/person-merge-history-controller.svelte';
  import { formatShortDate } from '../../util/format';
  import InlineNotice from '../common/InlineNotice.svelte';
  import Pager from '../common/Pager.svelte';
  import PersonMergeHistory from '../directory/PersonMergeHistory.svelte';
  import DetailRow from './DetailRow.svelte';

  const PAGE_LIMIT = 50;

  let { client, onOpenPerson, onSplitCommitted }: {
    client: APIClient;
    onOpenPerson: (personID: number) => void;
    onSplitCommitted: (context: PersonSplitCommittedContext) => void | Promise<void>;
  } = $props();

  let merges = $state<PersonMergeSummary[]>([]);
  let offset = $state(0);
  let hasNext = $state(false);
  let loading = $state(true);
  let error = $state<string | null>(null);
  let opened = $state<{ personID: number; mergeID: number } | null>(null);
  let wanted = 0;
  let request: AbortController | undefined;

  /** The rows on screen stay until the next page arrives, and when it fails. */
  async function load(at: number): Promise<void> {
    request?.abort();
    const current = request = new AbortController();
    wanted = at;
    loading = true;
    error = null;
    try {
      // One more than a page says whether another follows.
      const response = await listRecentPersonMerges({ limit: PAGE_LIMIT + 1, offset: at }, { ...client, signal: current.signal });
      if (current.signal.aborted) return;
      if (!response.data) error = response.error?.message ?? `Request failed (${response.response.status}).`;
      else if (at > 0 && !response.data.merges?.length) return await load(0);
      else {
        merges = (response.data.merges ?? []).slice(0, PAGE_LIMIT);
        hasNext = (response.data.merges?.length ?? 0) > PAGE_LIMIT;
        offset = at;
      }
    } catch (cause) {
      if (!current.signal.aborted) error = cause instanceof Error ? cause.message : 'Request failed.';
    }
    if (request === current) loading = false;
  }

  onMount(() => void load(0));
  onDestroy(() => request?.abort());

  const rows = $derived.by(() => {
    const scopes = workspaceLabels(merges.flatMap(item => [...item.labels.addresses, ...item.labels.profiles.flatMap(profile => profile.contact_points ?? [])]));
    return merges.map(item => {
      const row = mergeSummaryRow(item, scopes);
      const { id, absorbed_person_id, survivor_person_id, current_person_id, created_at } = item.merge;
      const meta = mergeRowMeta(item, row);
      return {
        // With nobody holding the merge now, its detail opens under the person it first went into.
        id, personID: current_person_id ?? survivor_person_id, day: mergeDay(created_at), at: formatShortDate(created_at),
        meta: current_person_id ? meta : { ...meta, text: `${meta.text} · nothing left to split` },
        title: mergeSentence(row.names.get(absorbed_person_id), row.names.get(survivor_person_id) ?? `Person ${survivor_person_id}`, row.absorbedAddress),
      };
    });
  });
  const days = $derived(MERGE_DAYS.map(label => ({ label, rows: rows.filter(row => row.day === label) })).filter(day => day.rows.length));

  /** A split, or anything else, may have changed the list while the merge was open. */
  function close(): void {
    opened = null;
    void load(offset);
  }
</script>

<div class="merge-history">
  {#if error}<InlineNotice message="Couldn't load merge history." actionLabel="Retry" onaction={() => void load(wanted)} details={error} />{/if}
  {#if loading && !merges.length}<p role="status">Loading merges…</p>
  {:else if !error && !merges.length}<EmptyState title="No merges yet" />{/if}
  {#each days as day (day.label)}
    <section aria-label={day.label}>
      <h3>{day.label}</h3>
      {#each day.rows as row (row.id)}
        <DetailRow actionLabel={`Open ${row.title} · ${row.at}`} onclick={() => opened = { personID: row.personID, mergeID: row.id }} description={row.meta}>{row.title}</DetailRow>
      {/each}
    </section>
  {/each}
  <Pager {offset} count={merges.length} {hasNext} disabled={loading} label="Merge history pages"
    onprevious={() => void load(Math.max(0, offset - PAGE_LIMIT))} onnext={() => void load(offset + PAGE_LIMIT)} />
</div>

{#if opened}
  <PersonMergeHistory {client} personID={opened.personID} initialMergeID={opened.mergeID} onClose={close}
    onOpenPerson={(id) => { opened = null; onOpenPerson(id); }} {onSplitCommitted} />
{/if}

<style>
  /* As wide as the pair cards, with the same gaps. */
  .merge-history { display: grid; max-width: 880px; gap: var(--section-gap); }
  section { min-width: 0; }
  h3 { margin: 0 0 var(--space-group); font-size: var(--type-heading-size); line-height: var(--type-heading-line); }
  p { margin: 0; color: var(--text-muted); font-size: var(--font-size-sm); }
</style>
