<script lang="ts">
  import { Button, EmptyState, overlayScrollbars, PageHeader, Spinner } from '@kenn-io/kit-ui';
  import { onMount } from 'svelte';
  import type { APIClient } from '../../api/client';
  import { getPulse } from '../../api/generated/api/api';
  import type { PulseResponse, RelationshipsHTTPRequestCadence, TimelineResult } from '../../api/generated/models';
  import { dateName } from '../../directory/dates';
  import { isRetryableStatus, mergeRows } from '../../directory/controller.svelte';
  import { dateWhen, dayLine, noDueDate, pastDue } from '../../pulse/words';
  import { readTimeline } from '../../timeline/api';
  import { windowLabel } from '../../timeline/format';
  import { handleRowKey } from '../../util/row-keys';
  import EmptyLine from '../common/EmptyLine.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import DetailRow from '../people/DetailRow.svelte';
  import DetailSection from '../people/DetailSection.svelte';
  import PulseCards from './PulseCards.svelte';

  const MORE_FAILED = 'Could not load more people';

  interface Props {
    client: APIClient;
    onOpenPerson: (id: number) => void;
    onOpenSources: () => void;
    onOpenPeople: (cadence?: RelationshipsHTTPRequestCadence) => void;
    onOpenTimeline: () => void;
    onOpenMessage: (id: number) => void;
    onOpenMeeting: (messageID: number) => void;
  }

  let { client, onOpenPerson, onOpenSources, onOpenPeople, onOpenTimeline, onOpenMessage, onOpenMeeting }: Props = $props();

  let pulse = $state.raw<PulseResponse>();
  let loading = $state<'pulse' | 'more' | null>(null);
  let error = $state('');
  let timeline = $state.raw<TimelineResult>();
  let meetingsFailed = $state(false);
  let readingMeetings = $state(false);
  let next = $state<HTMLElement>();
  let paged = false;
  const controller = new AbortController();
  const { signal } = controller;
  const dates = $derived(pulse?.dates.filter((date) => date.days_until <= 7) ?? []);
  // Welcome gives way to anything the cards can show, and to a meeting read that failed or came back incomplete.
  const welcome = $derived(pulse?.cadence_coverage.total === 0 && !pulse.dates.length && pulse.activity?.length === 0
    && !meetingsFailed && !timeline?.upcoming?.length && !timeline?.calendar_warnings?.length);

  // After a page, or when Load more is leaving, its focus moves to the row before it. This runs before
  // the DOM updates, so `j` carries on into the new rows.
  function keepPlace(): void {
    document.activeElement?.closest('.more')?.previousElementSibling
      ?.querySelector<HTMLElement>('li:last-child button')?.focus({ preventScroll: true });
  }

  async function load(cursor?: string): Promise<void> {
    if (loading) return;
    const failure = cursor ? MORE_FAILED : 'Could not load Pulse';
    loading = cursor ? 'more' : 'pulse';
    // Over a shown page a notice stays until the answer arrives, so a refresh doesn't blink it.
    if (!pulse) error = '';
    try {
      // A dropped request or a busy daemon keeps the rows and the cursor for another try.
      const { data, response } = await getPulse({ people_cursor: cursor }, { ...client, signal });
      if (!data) {
        // A refused cursor never works again: Try again and the next refresh start at page one.
        if (cursor && !isRetryableStatus(response.status)) paged = false;
        throw new Error(failure);
      }
      error = '';
      if (cursor && pulse) {
        paged = true;
        // A person whose due date moved between the two requests can be sent again; the rows are keyed by person.
        // The rows stay marked stale, even if this page isn't, until a refresh replaces them.
        pulse = {
          ...pulse, people: mergeRows(pulse.people, data.people), people_next_cursor: data.people_next_cursor,
          stale: pulse.stale || data.stale,
        };
      } else if (paged && data.today === pulse?.today && (data.stale || !pulse.stale)
        && data.cadence_coverage.overdue === pulse.cadence_coverage.overdue) {
        // Keep the reader's place while the day and count agree and due dates haven't finished updating.
        pulse = { ...data, people: pulse.people, people_next_cursor: pulse.people_next_cursor };
      } else {
        pulse = data;
        paged = false;
      }
    } catch {
      if (!signal.aborted) error = failure;
    } finally {
      if (cursor || !pulse?.people_next_cursor) keepPlace();
      loading = null;
    }
  }

  // Timeline has the meetings of the next 48 hours. It is read beside Pulse, so neither waits for the other,
  // on open and on Try again only: the read costs too much for the minute refresh.
  // Asking for the days that end today skips Timeline's search for older history.
  async function loadMeetings(): Promise<void> {
    readingMeetings = true;
    try {
      timeline = await readTimeline(client, { mode: 'day', days: 1 }, signal);
      meetingsFailed = false;
    } catch {
      if (!signal.aborted) meetingsFailed = true;
    } finally {
      readingMeetings = false;
    }
  }

  // Focus alone leaves a row that is already on screen where it is, with no ring after a click.
  function catchUp(): void {
    const section = next?.querySelector('section[aria-label="Catch up"]');
    section?.scrollIntoView({ block: 'start' });
    section?.querySelector<HTMLElement>('li button')?.focus({ preventScroll: true });
  }

  onMount(() => {
    void load();
    void loadMeetings();
    const timer = setInterval(() => {
      if (!document.hidden) void load();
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

<main class="pulse" aria-label="Pulse">
  <div class="heading">
    <PageHeader
      title={pulse ? windowLabel(pulse.today, pulse.today) : 'Pulse'}
      description={pulse && !welcome ? dayLine(dates, pulse.cadence_coverage, pulse.stale, pulse.streak) : undefined}
    />
  </div>

  <div class="body" {@attach overlayScrollbars({ axis: 'y' })}>
    <div class="content" class:wide={pulse && !welcome}>
      {#if !pulse}
        {#if error}
          <EmptyState title={error}>
            <Button label="Try again" onclick={() => void load()} />
          </EmptyState>
        {:else}
          <p class="state" role="status"><span aria-hidden="true"><Spinner size={14} label="" /></span> Loading Pulse…</p>
        {/if}
      {:else}
        {#if error && error !== MORE_FAILED}
          <InlineNotice message={error} actionLabel="Try again" onaction={() => { paged = false; void load(); }} />
        {/if}
        {#if welcome}
          <EmptyState title="Welcome to Pulse" description="Pulse shows upcoming birthdays and who you should catch up with. To get started:">
            <Button label="Add a source" onclick={onOpenSources} />
            <Button label="Save the people you talk to" onclick={() => onOpenPeople()} />
            <a class="guide" href="https://msgvault.io/docs/usage/people/#keep-in-touch-with-contact-lists" target="_blank" rel="noreferrer">Put people on a contact list</a>
          </EmptyState>
        {:else}
          <div class="next" bind:this={next}>
            <h2>Up next</h2>
            <!-- svelte-ignore a11y_no_static_element_interactions -- Row navigation moves focus to native buttons. -->
            <div class="groups" data-pulse-rows tabindex="-1" onkeydown={(event) => handleRowKey(event, 'li', 'li button')}>
              {#if dates.length}
                <DetailSection title="Birthdays and dates">
                  <ul>
                    {#each dates as date (`${date.person_id}:${date.date_kind}:${date.on}:${date.label ?? ''}`)}
                      {@render personRow(date.person_id, date.display_name, `${dateName(date)} · ${dateWhen(date)}`)}
                    {/each}
                  </ul>
                </DetailSection>
              {/if}
              {#if pulse.people.length || pulse.stale}
                <DetailSection title="Catch up">
                  <!-- A refresh that is still stale leaves this text alone, so it isn't announced again. -->
                  <div role="status">
                    {#if pulse.stale}<EmptyLine message="Due dates are being updated, so someone you just contacted may still show." />{/if}
                  </div>
                  <ul>
                    {#each pulse.people as person (person.id)}
                      {@render personRow(person.id, person.display_name, pastDue(person.cadence?.days_overdue ?? 0))}
                    {/each}
                  </ul>
                  {#if error === MORE_FAILED}
                    <div class="more"><InlineNotice message={error} actionLabel="Try again" onaction={() => void load(paged ? pulse?.people_next_cursor : undefined)} /></div>
                  {:else if pulse.people_next_cursor}
                    <div class="more">
                      <Button label={loading === 'more' ? 'Loading…' : 'Load more'} surface="soft" size="sm" disabled={loading !== null} focusableWhenDisabled onclick={() => void load(pulse?.people_next_cursor)} />
                    </div>
                  {/if}
                </DetailSection>
              {:else if !dates.length}
                <EmptyLine message="Nothing due today" />
              {/if}
              {#if pulse.cadence_coverage.unknown}
                <EmptyLine message={noDueDate(pulse.cadence_coverage.unknown)} />
              {/if}
            </div>
          </div>
          <PulseCards
            {pulse} {timeline} meetingsFailed={meetingsFailed && !readingMeetings} {personRow} onRetryMeetings={() => void loadMeetings()} onCatchUp={catchUp}
            {onOpenPeople} {onOpenPerson} {onOpenMessage} {onOpenMeeting}
          />
        {/if}
        <p class="elsewhere">Open loops and the rest of your meetings are in Timeline. <Button label="Open Timeline" class="text-action" onclick={onOpenTimeline} /></p>
      {/if}
    </div>
  </div>
</main>

<style>
  /* Follows Timeline: the date and day line stay put; the rows scroll under them at a readable width. */
  .pulse { display: flex; min-height: 0; height: 100%; flex-direction: column; background: var(--bg-canvas); container: pulse / inline-size; }
  /* The rule keeps rows that scroll under the header apart from the day line, as Timeline's does. */
  .heading { --page-header-gap: 0px; --page-header-parent-gap: 0px; display: grid; padding: var(--space-5) var(--page-gutter) 0; border-bottom: 1px solid var(--border-muted); }
  .body { min-height: 0; flex: 1; overflow-y: auto; overflow-wrap: anywhere; }
  .content { display: grid; grid-template-columns: minmax(0, 1fr); gap: var(--space-section); box-sizing: border-box; max-width: 56rem; padding: var(--space-pane) var(--page-gutter) var(--space-section); }
  /* With room beside the list the cards sit at its right, since a long Catch up would bury them below it. */
  @container pulse (min-width: 60rem) {
    .content.wide { grid-template-columns: minmax(0, 1fr) 22rem; align-items: start; max-width: 72rem; }
    .content.wide > :global(.inline-notice), .elsewhere { grid-column: 1 / -1; }
  }
  .next { display: grid; gap: var(--space-group); min-width: 0; }
  .groups { display: grid; gap: var(--space-section); min-width: 0; outline: none; }
  h2 { margin: 0; font-size: var(--type-title-size); line-height: var(--type-title-line); }
  /* Rows reach past the column by their own inset: the text lines up with the headings, clear of the hover fill's edge and the focus ring. */
  ul { --row-pad-x: var(--space-group); margin: 0 calc(-1 * var(--row-pad-x)); padding: 0; list-style: none; }
  .more { margin-top: var(--space-group); }
  .elsewhere { display: flex; flex-wrap: wrap; align-items: baseline; column-gap: var(--space-group); margin: 0; color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .guide { align-self: center; color: var(--link-ink); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .state { display: flex; align-items: center; gap: var(--space-2); margin: 0; color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
</style>
