<script lang="ts">
  import { Button, EmptyState, PageHeader, Spinner } from '@kenn-io/kit-ui';
  import { onMount } from 'svelte';
  import type { APIClient } from '../../api/client';
  import { getPulse, listDirectoryPeople } from '../../api/generated/api/api';
  import type { PulseResponse } from '../../api/generated/models';
  import { dateWhat, dateWhen, dayLine, pastDue } from '../../pulse/words';
  import { windowLabel } from '../../timeline/format';
  import { handleRowKey } from '../../util/row-keys';
  import InlineNotice from '../common/InlineNotice.svelte';
  import DetailRow from '../people/DetailRow.svelte';
  import DetailSection from '../people/DetailSection.svelte';

  interface Props {
    client: APIClient;
    onOpenPerson: (id: number) => void;
    onOpenSources: () => void;
    onOpenPeople: () => void;
    onOpenTimeline: () => void;
  }

  let { client, onOpenPerson, onOpenSources, onOpenPeople, onOpenTimeline }: Props = $props();

  let pulse = $state.raw<PulseResponse>();
  let loading = $state<'pulse' | 'more' | null>(null);
  let error = $state('');
  let paged = false;
  const controller = new AbortController();
  const { signal } = controller;
  const dates = $derived(pulse?.dates.filter((date) => date.days_until >= 0 && date.days_until <= 7) ?? []);
  const welcome = $derived(pulse?.cadence_coverage.total === 0 && !pulse.dates.length);

  async function load(cursor?: string): Promise<void> {
    if (loading) return;
    const failure = cursor ? 'Could not load more people' : 'Could not load Pulse';
    loading = cursor ? 'more' : 'pulse';
    error = '';
    try {
      if (cursor && pulse) {
        const { data } = await listDirectoryPeople(
          { cadence: 'overdue', sort: 'most_overdue', cursor }, { ...client, signal },
        );
        if (!data) throw new Error(failure);
        pulse = { ...pulse, people: [...pulse.people, ...data.people], people_next_cursor: data.next_cursor };
        paged = true;
      } else {
        const { data } = await getPulse({ ...client, signal });
        if (!data) throw new Error(failure);
        pulse = data;
        paged = false;
      }
    } catch {
      if (!signal.aborted) error = failure;
    } finally {
      loading = null;
    }
  }

  onMount(() => {
    void load();
    const timer = setInterval(() => {
      if (!document.hidden && !paged) void load();
    }, 60_000);
    return () => {
      clearInterval(timer);
      controller.abort();
    };
  });
</script>

{#snippet personRow(id: number, name: string | undefined, description: string)}
  {@const label = name || 'Unnamed person'}
  <li>
    <DetailRow actionLabel={`Open ${label}, ${description}`} {description} onclick={() => onOpenPerson(id)}>{label}</DetailRow>
  </li>
{/snippet}

<main aria-label="Pulse">
  <PageHeader
    title={pulse ? windowLabel(pulse.today, pulse.today) : 'Pulse'}
    description={pulse && !welcome ? dayLine(dates, pulse.cadence_coverage) : undefined}
  />
  {#if !pulse}
    {#if error}
      <EmptyState title={error}>
        <Button label="Try again" onclick={() => void load()} />
      </EmptyState>
    {:else}
      <p role="status"><Spinner size={14} label="" /> Loading Pulse…</p>
    {/if}
  {:else}
    {#if error}
      <InlineNotice message={error} actionLabel="Try again" onaction={() => void load()} />
    {/if}
    {#if welcome}
      <EmptyState title="Welcome to Pulse">
        <Button label="Add a source" onclick={onOpenSources} />
        <Button label="Save the people you talk to" onclick={onOpenPeople} />
        <a href="https://msgvault.io/docs/usage/people/#keep-in-touch-with-contact-lists" target="_blank" rel="noreferrer">Put people on a contact list</a>
      </EmptyState>
    {:else}
      <h2>Up next</h2>
      <!-- svelte-ignore a11y_no_static_element_interactions -- Row navigation moves focus to native buttons. -->
      <div data-pulse-rows tabindex="-1" onkeydown={(event) => handleRowKey(event, 'li', 'li button')}>
        {#if dates.length}
          <DetailSection title="Birthdays and dates">
            <ul>
              {#each dates as date}
                {@render personRow(date.person_id, date.display_name, `${dateWhat(date)} · ${dateWhen(date)}`)}
              {/each}
            </ul>
          </DetailSection>
        {/if}
        {#if pulse.people.length}
          <DetailSection title="Catch up">
            <ul>
              {#each pulse.people as person}
                {@render personRow(person.id, person.display_name, pastDue(person.cadence?.days_overdue ?? 0))}
              {/each}
            </ul>
            {#if pulse.people_next_cursor && !error}
              <Button label={loading === 'more' ? 'Loading…' : 'Load more'} disabled={!!loading} onclick={() => void load(pulse?.people_next_cursor)} />
            {/if}
          </DetailSection>
        {:else if !dates.length}
          <p>Nothing due today</p>
        {/if}
      </div>
      <p>Open loops, promises and meetings are in Timeline. <Button label="Open Timeline" onclick={onOpenTimeline} /></p>
    {/if}
  {/if}
</main>
