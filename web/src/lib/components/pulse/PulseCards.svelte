<script lang="ts">
  import { ActivityGrid, Button, Card, SegmentedMeter, Spinner, type MeterSegment } from '@kenn-io/kit-ui';
  import type { Snippet } from 'svelte';
  import type { PulseResponse, RelationshipsHTTPRequestCadence, TimelineResult } from '../../api/generated/models';
  import { dateName } from '../../directory/dates';
  import { activityDays, compareFourWeeks, dateWhen } from '../../pulse/words';
  import { zoneNote } from '../../timeline/format';
  import EmptyLine from '../common/EmptyLine.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import TimelineEntry from '../timeline/TimelineEntry.svelte';

  interface Props {
    pulse: PulseResponse;
    /** The last answer from Timeline, which holds the meetings of the next 48 hours. */
    timeline: TimelineResult | undefined;
    meetingsFailed: boolean;
    /** Up next's person row, so a date reads and opens the same in both places. */
    personRow: Snippet<[number, string | undefined, string]>;
    onRetryMeetings: () => void;
    onCatchUp: () => void;
    onOpenPeople: (cadence?: RelationshipsHTTPRequestCadence) => void;
    onOpenPerson: (id: number) => void;
    onOpenMessage: (id: number) => void;
    onOpenMeeting: (messageID: number) => void;
  }

  let {
    pulse, timeline, meetingsFailed, personRow, onRetryMeetings, onCatchUp, onOpenPeople, onOpenPerson,
    onOpenMessage, onOpenMeeting,
  }: Props = $props();

  const id = $props.id();
  // Left out when the calendar is too large to read.
  const days = $derived(pulse.activity && activityDays(pulse.today, pulse.activity));
  const coverage = $derived(pulse.cadence_coverage);
  const listed = $derived(coverage.total - coverage.no_list);
  const within = $derived(coverage.scheduled - coverage.overdue);
  // Each key is the People filter that its legend name opens.
  const segments = $derived<(MeterSegment & { key: RelationshipsHTTPRequestCadence })[]>([
    { key: 'ok', label: 'Within cadence', value: within, tone: 'success' },
    { key: 'overdue', label: 'Overdue', value: coverage.overdue, tone: 'warning' },
    { key: 'unknown', label: 'No contact yet', value: coverage.unknown, tone: 'muted' },
  ]);
  const meetings = $derived(timeline?.upcoming ?? []);
  // Meetings a calendar series could not produce are absent, not known to be none.
  const meetingsMissing = $derived(Boolean(timeline?.calendar_warnings?.length));
  // Up next has the dates through day seven.
  const dates = $derived(pulse.dates.filter((date) => date.days_until > 7));
  const nothing = $derived(Boolean(timeline) && !meetingsFailed && !meetingsMissing && !meetings.length && !dates.length);
  const note = $derived(timeline ? zoneNote(timeline) : '');
</script>

<div class="cards">
  <section aria-labelledby={`${id}-activity`}>
    <Card>
      <div class="card">
        <h2 id={`${id}-activity`}>Activity</h2>
        {#if days}
          <ActivityGrid {days} end={pulse.today} weeks={12} ariaLabel="Messages and meetings by day, last 12 weeks" />
          <p class="line">{compareFourWeeks(days)}</p>
        {:else}
          <p class="line">Can't show activity: your calendar has too many repeating meetings.</p>
        {/if}
      </div>
    </Card>
  </section>

  <section aria-labelledby={`${id}-keeping`}>
    <Card>
      <!-- 44px targets on touch. The Activity card goes without, since that would stretch its squares. -->
      <div class="card touch-controls">
        <h2 id={`${id}-keeping`}>Keeping up</h2>
        {#if listed}
          <p class="line">{within} of {listed} within cadence</p>
          <SegmentedMeter {segments} ariaLabel="People on a contact list" onselect={(key) => onOpenPeople(key as RelationshipsHTTPRequestCadence)} />
          {#if coverage.overdue}
            <Button label={`${coverage.overdue} to catch up`} class="text-action" onclick={onCatchUp} />
          {/if}
        {:else}
          <p class="line">No one is on a contact list yet</p>
          <Button label="Choose people" surface="soft" size="sm" onclick={() => onOpenPeople()} />
        {/if}
      </div>
    </Card>
  </section>

  <section aria-labelledby={`${id}-coming`}>
    <Card>
      <div class="card touch-controls">
        <h2 id={`${id}-coming`}>Coming up</h2>
        {#if nothing}
          <EmptyLine message="Nothing coming up" />
        {:else}
          <div class="meetings">
            <h3>Up to 10 meetings in the next 48 hours</h3>
            {#if meetingsFailed}
              <InlineNotice message="Could not load meetings" actionLabel="Try again" onaction={onRetryMeetings} />
            {/if}
            {#if meetingsMissing}
              <EmptyLine message="Some recurring meetings couldn't be read, so meetings may be missing." />
            {/if}
            {#if timeline && meetings.length}
              {#if note}<p class="note">{note}</p>{/if}
              <ul class="entries">
                {#each meetings as entry, index (`${entry.ref}:${index}`)}
                  <TimelineEntry {entry} timezone={timeline.timezone} now={timeline.now} showDate {onOpenPerson} {onOpenMessage} {onOpenMeeting} />
                {/each}
              </ul>
            {:else if timeline}
              {#if !meetingsFailed && !meetingsMissing}<EmptyLine message="No meetings" />{/if}
            {:else if !meetingsFailed}
              <p class="state" role="status"><span aria-hidden="true"><Spinner size={14} label="" /></span> Loading meetings…</p>
            {/if}
          </div>
          {#if dates.length}
            <div class="dates">
              <h3>Birthdays and dates</h3>
              <ul class="rows">
                {#each dates as date (`${date.person_id}:${date.date_kind}:${date.on}:${date.label ?? ''}`)}
                  {@render personRow(date.person_id, date.display_name, `${dateName(date)} · ${dateWhen(date)}`)}
                {/each}
              </ul>
            </div>
          {/if}
        {/if}
      </div>
    </Card>
  </section>
</div>

<style>
  .cards { display: grid; grid-template-columns: minmax(0, 1fr); gap: var(--space-section); align-content: start; min-width: 0; }
  section { min-width: 0; }
  .card { display: grid; grid-template-columns: minmax(0, 1fr); gap: var(--space-group); }
  /* A text action or button is as wide as its words, on the card's left edge. */
  .card > :global(.kit-button) { justify-self: start; }
  h2 { margin: 0; font-size: var(--type-title-size); line-height: var(--type-title-line); }
  h3 { margin: 0; font-size: var(--type-heading-size); line-height: var(--type-heading-line); }
  .line { margin: 0; font-size: var(--type-body-size); line-height: var(--type-body-line); }
  /* The meeting rows stack here as they do in a narrow Timeline. */
  .meetings { container: timeline / inline-size; }
  .meetings, .dates { display: grid; grid-template-columns: minmax(0, 1fr); gap: var(--space-group); min-width: 0; }
  /* More room above the second heading than below it, so it reads with its dates. */
  .meetings + .dates { margin-top: var(--space-group); }
  /* As in Up next, rows reach past the text by their own inset, meetings too, so their rules line up. */
  ul { --row-pad-x: var(--space-group); margin: 0 calc(-1 * var(--row-pad-x)); padding: 0; list-style: none; }
  .entries > :global(li) { padding-inline: var(--row-pad-x); }
  /* The last row's rule would run just above the card's edge as a second line. */
  .rows > :global(li:last-child > .detail-row) { box-shadow: none; }
  .note { margin: 0; color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .state { display: flex; align-items: center; gap: var(--space-2); margin: 0; color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  /* A text action takes its height from --control-h, which touch-controls alone doesn't reach. */
  @media (hover: none), (pointer: coarse) {
    .card.touch-controls { --control-h: 44px; }
  }
</style>
