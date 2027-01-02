<script lang="ts">
  import { Button, monthLabels, periodBounds, todayStr } from '@kenn-io/kit-ui';
  import { untrack } from 'svelte';
  import type { APIClient } from '../../api/client';
  import { listPersonDayEntries } from '../../api/generated/api/api';
  import type { AttributeDefinition, DailyNoteEntry, NoteTarget } from '../../api/generated/models';
  import { errorMessage } from '../../api/session.svelte';
  import { dayHeading } from '../../timeline/format';
  import EmptyLine from '../common/EmptyLine.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import DetailSection from '../people/DetailSection.svelte';
  import NoteCaptureReview from './NoteCaptureReview.svelte';
  import NoteComposer, { savingNotes } from './NoteComposer.svelte';
  import NoteEntryCard from './NoteEntryCard.svelte';

  let { client, personID, refreshKey = '', onOpenPerson, onAnnounce, definitions = [], onOpenSettings, onProfileChanged }: {
    client: APIClient; personID: number; refreshKey?: string; onOpenPerson?: (id: number) => void; onAnnounce?: (message: string) => void;
    definitions?: AttributeDefinition[]; onOpenSettings?: (category?: string) => void; onProfileChanged?: () => void;
  } = $props();

  const PAGE = 20;
  const months = monthLabels('long');
  let entries = $state<DailyNoteEntry[]>([]);
  let people = $state<NoteTarget[]>([]);
  let total = $state(0);
  let loading = $state(true);
  let failure = $state<{ details: string; retry: () => void }>();
  let generation = 0;
  /** The note whose suggestions are open, held here so a reload of the list keeps the dialog. */
  let reviewing = $state<number>();

  /** Entries arrive newest first, so a heading goes wherever the title changes. */
  const titles = $derived.by(() => {
    const week = periodBounds('week', todayStr());
    return entries.map((entry) => entry.local_date >= week.from && entry.local_date <= week.to ? 'This week'
      : `${months[Number(entry.local_date.slice(5, 7)) - 1]} ${entry.local_date.slice(0, 4)}`);
  });

  /** Reads the entries shown again, and with `more` the next page too. */
  async function load(more = false): Promise<void> {
    const current = ++generation;
    // Reads the whole window, because a note added elsewhere moves every offset. The API returns 500 at most.
    const wanted = more ? entries.length + PAGE : Math.min(Math.max(entries.length, PAGE), 500);
    const offset = Math.max(0, wanted - 500);
    loading = true;
    failure = undefined;
    try {
      const { data, error } = await listPersonDayEntries({ id: personID }, { limit: wanted - offset, offset }, client);
      if (current !== generation) return;
      if (!data) throw new Error(errorMessage(error, ''));
      const page = data.entries ?? [];
      const names = data.people ?? [];
      const read = new Set(page.map((entry) => entry.id));
      entries = [...entries.slice(0, offset).filter((entry) => !read.has(entry.id)), ...page];
      people = offset ? [...people, ...names] : names;
      total = data.total_count;
    } catch (cause) {
      if (current === generation) failure = { details: errorMessage(cause, ''), retry: () => void load(more) };
    } finally {
      if (current === generation) loading = false;
    }
  }

  // Loads at first, when `refreshKey` changes (a merge can bring notes in) and when a save ends.
  $effect(() => {
    void refreshKey;
    if (savingNotes.has(personID)) return;
    untrack(() => void load());
  });
</script>

<DetailSection title="Dated notes">
  <NoteComposer {client} {personID} {onAnnounce} onCapture={(id) => reviewing = id} />
  <div class="list">
    {#if failure}<InlineNotice message="Couldn't load dated notes" details={failure.details || undefined} actionLabel="Retry" onaction={failure.retry} />{/if}
    {#if entries.length}
      <div>
        {#each entries as entry, index (entry.id)}
          {#if titles[index] !== titles[index - 1]}<h4>{titles[index]}</h4>{/if}
          <NoteEntryCard {client} {personID} {entry} {people} {onOpenPerson} onChanged={() => void load()} onCapture={(id) => reviewing = id}
            label={dayHeading(entry.local_date, entry.local_date.slice(0, 4)).replace(/ (?=\d)/, '\u00a0')} />
        {/each}
      </div>
    {/if}
    {#if loading && !entries.length}<p role="status">Loading…</p>
    {:else if !loading && !failure && !entries.length}<EmptyLine message="No dated notes yet" />
    {:else if entries.length < total && !failure}<div><Button label="Show more" disabled={loading} onclick={() => void load(true)} /></div>{/if}
  </div>
</DetailSection>
{#if reviewing !== undefined}
  <NoteCaptureReview {client} {personID} entryID={reviewing} {definitions} {people} {onOpenSettings} onClose={() => reviewing = undefined}
    onSaved={() => { void load(); onProfileChanged?.(); }} />
{/if}

<style>
  .list { display: flex; min-width: 0; flex-direction: column; gap: var(--space-section); margin-top: var(--space-pane); }
  /* The subgroup heading of a DetailSection. */
  h4 { margin: 0; color: var(--text-muted); font-size: var(--type-heading-size); font-weight: 500; line-height: var(--type-heading-line); }
  h4:not(:first-child) { margin-top: var(--space-section); }
  p { margin: 0; color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
</style>
