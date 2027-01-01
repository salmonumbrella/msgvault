<script module lang="ts">
  // The one Undo message. It outlives the page that showed it.
  let undoFlash: number | undefined;
  // Page loads and writes run one at a time, across pages, so none reads or writes around another.
  let turn: Promise<unknown> = Promise.resolve();
</script>

<script lang="ts">
  import {
    Button, dismissFlash, EmptyState, Menu, MenuContent, MenuItem, MenuTrigger, overlayScrollbars, PageHeader, showFlash,
    Spinner,
  } from '@kenn-io/kit-ui';
  import { onMount, tick } from 'svelte';
  import type { APIClient } from '../../api/client';
  import {
    completeReminder, getPulse, listReminders, patchReminder, reopenReminder, snoozeReminder,
  } from '../../api/generated/api/api';
  import type { PersonReminder, PulseResponse } from '../../api/generated/models';
  import { dateName } from '../../directory/dates';
  import { isRetryableStatus, mergeRows } from '../../directory/controller.svelte';
  import { dateWhen, dayLine, noDueDate, pastDue, reminderGroups, reminderWhen } from '../../pulse/words';
  import { addDays, dayHeading, windowLabel } from '../../timeline/format';
  import { focusRow, handleRowKey } from '../../util/row-keys';
  import EmptyLine from '../common/EmptyLine.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import DetailRow from '../people/DetailRow.svelte';
  import DetailSection from '../people/DetailSection.svelte';

  const MORE_FAILED = 'Could not load more people';
  const REMINDER_GROUPS = [['overdue', 'Overdue'], ['today', 'Today'], ['week', 'This week']] as const;
  const SNOOZES = [['Tomorrow', 1], ['In 3 days', 3], ['Next week', 7], ['Next month', 30]] as const;
  const FLASH_MS = 8000;
  const REMINDER_PAGE = 500;
  const byDate = (a: PersonReminder, b: PersonReminder) => a.effective_date.localeCompare(b.effective_date) || a.id - b.id;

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
  let reminders = $state.raw<PersonReminder[]>([]);
  let remindersFailed = $state(false);
  let paged = false;
  let main = $state<HTMLElement>();
  const controller = new AbortController();
  const { signal } = controller;
  const dates = $derived(pulse?.dates.filter((date) => date.days_until <= 7) ?? []);
  const groups = $derived(pulse ? reminderGroups(reminders, pulse.today) : { overdue: [], today: [], week: [] });
  const welcome = $derived(pulse?.cadence_coverage.total === 0 && !pulse.dates.length && !reminders.length);

  // After a page, or when Load more is leaving, its focus moves to the row before it. This runs before
  // the DOM updates, so `j` carries on into the new rows.
  function keepPlace(): void {
    document.activeElement?.closest('.more')?.previousElementSibling
      ?.querySelector<HTMLElement>('li:last-child button')?.focus({ preventScroll: true });
  }

  const rowButtons = () => [...main?.querySelectorAll<HTMLElement>('[data-pulse-rows] li .row-hit') ?? []];

  // Call before the rows change and the result after: when the focused reminder row has left or
  // moved, focus goes to the row now in its place.
  function holdFocus(): () => void {
    const row = document.activeElement?.closest<HTMLElement>('li[data-reminder]');
    if (!row) return () => {};
    const on = row.dataset.on;
    const index = rowButtons().findIndex((button) => row.contains(button));
    return () => void tick().then(() => {
      if (row.isConnected && row.dataset.on === on && row.contains(document.activeElement)) return;
      const rows = rowButtons();
      focusRow(rows[index] ?? rows.at(-1)
        ?? main?.querySelector<HTMLElement>('[data-pulse-rows], .kit-empty-state button'), 'li');
    });
  }

  function inTurn<T>(job: () => Promise<T>): Promise<T> {
    const result = turn.then(job);
    turn = result.catch(() => {});
    return result;
  }

  async function readReminders(today: string, from: APIClient): Promise<PersonReminder[] | undefined> {
    try {
      const due_on_or_before = addDays(today, 7);
      let all: PersonReminder[] = [];
      // A short page is the last one. A failed page fails the read, so part of the list never shows as all of it.
      // Pages overlap by 50, so a row that moves up when another leaves between two reads is still read.
      for (let offset = 0; ; offset += REMINDER_PAGE - 50) {
        const { data } = await listReminders(
          { due_on_or_before, limit: REMINDER_PAGE, offset: offset || undefined }, from);
        if (!data) return;
        // The overlap, and a reminder added between two pages, send rows twice; they are keyed by reminder,
        // and the later copy is kept.
        all = mergeRows(data.reminders, all);
        if (data.reminders.length < REMINDER_PAGE) return all.sort(byDate);
      }
    } catch {
      // A dropped request is reported like a refused one.
    }
  }

  // Writes have no abort signal, so Undo still works after a row was opened. A stored write shows at
  // once. A failed one is said, and the page is read again so the rows show what is stored.
  async function send(
    failure: string, write: () => Promise<{ data?: PersonReminder }>,
  ): Promise<PersonReminder | undefined> {
    let stored: PersonReminder | undefined;
    try {
      stored = (await write()).data;
    } catch {
      // A dropped request is reported like a refused one.
    }
    if (!stored) {
      flashFailure(failure);
      await load();
      return;
    }
    const settle = holdFocus();
    const others = reminders.filter((reminder) => reminder.id !== stored.id);
    reminders = stored.completed_at || stored.effective_date > addDays(pulse!.today, 7) ? others
      : [...others, stored].sort(byDate);
    settle();
    return stored;
  }

  function flashFailure(message: string): void {
    showFlash(message, { tone: 'danger', durationMs: FLASH_MS });
  }

  async function revert(reminder: PersonReminder, undo: () => Promise<{ data?: PersonReminder }>): Promise<void> {
    if (!await inTurn(() => send(`Could not undo “${reminder.title}”`, undo))) return;
    await tick();
    // The Undo button went with its message.
    if (document.activeElement === document.body) {
      focusRow(main?.querySelector<HTMLElement>(`li[data-reminder="${reminder.id}"] .row-hit`), 'li');
    }
  }

  function dismissUndo(): void {
    // Without an id, dismissFlash would dismiss every message.
    if (undoFlash !== undefined) dismissFlash(undoFlash);
  }

  function flashUndo(message: string, reminder: PersonReminder, undo: () => Promise<{ data?: PersonReminder }>): void {
    // An older Undo would overwrite this change.
    dismissUndo();
    undoFlash = showFlash(message, {
      durationMs: FLASH_MS, action: { label: 'Undo', onclick: () => void revert(reminder, undo) },
    });
  }

  function finish(reminder: PersonReminder): void {
    const path = { id: reminder.id };
    dismissUndo();
    void inTurn(async () => {
      // A write that was still pending at the press has shown its own Undo since.
      dismissUndo();
      if (!await send(`Could not mark “${reminder.title}” done`, () => completeReminder(path, client))) return;
      flashUndo(`Marked “${reminder.title}” done`, reminder, () => reopenReminder(path, client));
    });
  }

  function snooze(reminder: PersonReminder, days: number): void {
    const path = { id: reminder.id };
    const failure = `Could not snooze “${reminder.title}”`;
    dismissUndo();
    void inTurn(async () => {
      dismissUndo();
      // The day and the earlier snooze date may have changed since the page was read.
      const fresh = await load() && reminders.find((row) => row.id === reminder.id);
      if (!fresh) return flashFailure(failure);
      const before = fresh.snoozed_until ?? null;
      const until = addDays(pulse!.today, days);
      const stored = await send(failure, () => snoozeReminder(path, { until }, client));
      if (!stored) return;
      const on = stored.effective_date;
      flashUndo(`Snoozed “${reminder.title}” until ${dayHeading(on, on.slice(0, 4))}`, reminder,
        () => patchReminder(path, { snoozed_until: before }, client));
    });
  }

  // `d` and `s` press the focused reminder row's buttons. Preventing the default keeps the global
  // keys out, and a held key acts once, so it can't finish the next row too.
  function rowKey(event: KeyboardEvent): void {
    const row = (event.target as Element).closest('li[data-reminder]');
    if (row && (event.key === 'd' || event.key === 's')
      && !(event.defaultPrevented || event.metaKey || event.ctrlKey || event.altKey)) {
      event.preventDefault();
      if (!event.repeat) row.querySelectorAll<HTMLButtonElement>('.actions button')[event.key === 'd' ? 0 : 1]?.click();
      return;
    }
    handleRowKey(event, 'li', 'li .row-hit');
  }

  // Reads the page, reminders included for the first page. True when both reads worked.
  async function load(cursor?: string, asked = false): Promise<boolean> {
    const failure = cursor ? MORE_FAILED : 'Could not load Pulse';
    // Over a shown page a notice stays until the answer arrives, so a refresh doesn't blink it.
    if (!pulse) error = '';
    // Leaving Pulse ends the page's own loads, not the read a Snooze or a failed write makes.
    const from = asked ? { ...client, signal } : client;
    try {
      // A dropped request or a busy daemon keeps the rows and the cursor for another try.
      const { data, response } = await getPulse({ people_cursor: cursor }, from);
      if (!data) {
        // A refused cursor never works again: Try again and the next refresh start at page one.
        if (cursor && !isRetryableStatus(response.status)) paged = false;
        throw new Error(failure);
      }
      // The first page waits for the reminders, so rows don't move under the pointer.
      const rows = cursor ? undefined : await readReminders(data.today, from);
      const settle = holdFocus();
      if (!cursor) {
        if (rows) reminders = rows;
        remindersFailed = !rows;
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
        pulse = { ...pulse, dates: data.dates, stale: data.stale };
      } else {
        pulse = data;
        paged = false;
      }
      settle();
      return !!rows;
    } catch {
      if (!signal.aborted) error = failure;
      return false;
    } finally {
      if (cursor || !pulse?.people_next_cursor) keepPlace();
      // Only the load that was asked for frees the next one; Snooze's own read leaves it waiting.
      if (asked) loading = null;
    }
  }

  // A load the page or the reader asks for. While one waits or runs, another is not queued.
  // `cursor` is read when the turn starts, as the load before it may have replaced the pages.
  function ask(cursor?: () => string | undefined): void {
    if (loading) return;
    loading = cursor ? 'more' : 'pulse';
    void inTurn(() => load(cursor?.(), true));
  }

  onMount(() => {
    ask();
    const timer = setInterval(() => {
      if (!document.hidden) ask();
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

{#snippet reminderRow(reminder: PersonReminder, today: string)}
  {@const label = reminder.person_name || 'Unnamed person'}
  {@const when = reminderWhen(reminder, today)}
  <li data-reminder={reminder.id} data-on={reminder.effective_date}>
    <DetailRow actionLabel={`Open ${label}, ${reminder.title}, ${when}`} description={`${label} · ${when}`} onclick={() => onOpenPerson(reminder.person_id)}>
      {reminder.title}
      {#snippet actions()}
        <Button label="Done" ariaLabel={`Done: ${reminder.title}, ${label}`} class="text-action" size="sm" onclick={() => finish(reminder)} />
        <Menu align="end">
          <MenuTrigger ariaLabel={`Snooze: ${reminder.title}, ${label}`}>
            {#snippet child({ attachment })}
              <button type="button" class="kit-button text-action snooze" {@attach attachment}><span>Snooze</span></button>
            {/snippet}
          </MenuTrigger>
          <MenuContent ariaLabel={`Snooze: ${reminder.title}, ${label}`}>
            {#each SNOOZES as [choice, days] (days)}
              <MenuItem onselect={() => snooze(reminder, days)}>{choice}</MenuItem>
            {/each}
          </MenuContent>
        </Menu>
      {/snippet}
    </DetailRow>
  </li>
{/snippet}

<main bind:this={main} class="pulse" aria-label="Pulse">
  <div class="heading">
    <PageHeader
      title={pulse ? windowLabel(pulse.today, pulse.today) : 'Pulse'}
      description={pulse && !welcome ? dayLine(dates, pulse.cadence_coverage, pulse.stale,
        { overdue: groups.overdue.length, today: groups.today.length, loaded: !remindersFailed }) : undefined}
    />
  </div>

  <div class="body" {@attach overlayScrollbars({ axis: 'y' })}>
    <div class="content">
      {#if !pulse}
        {#if error}
          <EmptyState title={error}>
            <Button label="Try again" onclick={() => ask()} />
          </EmptyState>
        {:else}
          <p class="state" role="status"><span aria-hidden="true"><Spinner size={14} label="" /></span> Loading Pulse…</p>
        {/if}
      {:else}
        {#if error && error !== MORE_FAILED}
          <InlineNotice message={error} actionLabel="Try again" onaction={() => { paged = false; ask(); }} />
        {/if}
        {#if remindersFailed}
          <InlineNotice message="Could not load reminders" actionLabel="Try again" onaction={() => ask()} />
        {/if}
        {#if welcome}
          <EmptyState title="Welcome to Pulse" description="Pulse shows upcoming birthdays and who you should catch up with. To get started:">
            <Button label="Add a source" onclick={onOpenSources} />
            <Button label="Save the people you talk to" onclick={onOpenPeople} />
            <a class="guide" href="https://msgvault.io/docs/usage/people/#keep-in-touch-with-contact-lists" target="_blank" rel="noreferrer">Put people on a contact list</a>
          </EmptyState>
        {:else}
          <div class="next">
            <h2>Up next</h2>
            <!-- svelte-ignore a11y_no_static_element_interactions -- Row navigation moves focus to native buttons. -->
            <div class="groups" data-pulse-rows tabindex="-1" onkeydown={rowKey}>
              {#each REMINDER_GROUPS as [group, title] (group)}
                {#if groups[group].length}
                  <DetailSection {title}>
                    <ul>
                      {#each groups[group] as reminder (reminder.id)}
                        {@render reminderRow(reminder, pulse.today)}
                      {/each}
                    </ul>
                  </DetailSection>
                {/if}
              {/each}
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
                    <div class="more"><InlineNotice message={error} actionLabel="Try again" onaction={() => ask(() => paged ? pulse?.people_next_cursor : undefined)} /></div>
                  {:else if pulse.people_next_cursor}
                    <div class="more">
                      <Button label={loading === 'more' ? 'Loading…' : 'Load more'} surface="soft" size="sm" disabled={loading !== null} focusableWhenDisabled onclick={() => ask(() => pulse?.people_next_cursor)} />
                    </div>
                  {/if}
                </DetailSection>
              {:else if !dates.length && !reminders.length && !remindersFailed}
                <EmptyLine message="Nothing due today" />
              {/if}
              {#if pulse.cadence_coverage.unknown}
                <EmptyLine message={noDueDate(pulse.cadence_coverage.unknown)} />
              {/if}
            </div>
          </div>
        {/if}
        <p class="elsewhere">Open loops and meetings are in Timeline. <Button label="Open Timeline" class="text-action" onclick={onOpenTimeline} /></p>
      {/if}
    </div>
  </div>
</main>

<style>
  /* Follows Timeline: the date and day line stay put; the rows scroll under them at a readable width. */
  .pulse { display: flex; min-height: 0; height: 100%; flex-direction: column; background: var(--bg-canvas); }
  /* The rule keeps rows that scroll under the header apart from the day line, as Timeline's does. */
  .heading { --page-header-gap: 0px; --page-header-parent-gap: 0px; display: grid; padding: var(--space-5) var(--page-gutter) 0; border-bottom: 1px solid var(--border-muted); }
  .body { min-height: 0; flex: 1; overflow-y: auto; overflow-wrap: anywhere; }
  .content { display: grid; grid-template-columns: minmax(0, 1fr); gap: var(--space-section); box-sizing: border-box; max-width: 56rem; padding: var(--space-pane) var(--page-gutter) var(--space-section); }
  .next { display: grid; gap: var(--space-group); min-width: 0; }
  .groups { display: grid; gap: var(--space-section); min-width: 0; outline: none; }
  h2 { margin: 0; font-size: var(--type-title-size); line-height: var(--type-title-line); }
  /* Rows reach past the column by their own inset: the text lines up with the headings, clear of the hover fill's edge and the focus ring. */
  ul { --row-pad-x: var(--space-group); margin: 0 calc(-1 * var(--row-pad-x)); padding: 0; list-style: none; }
  .more { margin-top: var(--space-group); }
  /* Snooze matches Done's text action. DetailRow would squeeze kit's own menu trigger into a square. */
  li :global(.kit-menu) { display: flex; }
  /* `.text-action` is shared; these are what kit's Button keeps to its own element. */
  .snooze { display: flex; align-items: center; border-radius: var(--radius-md); font-weight: var(--font-weight-medium, 500); cursor: pointer; transition: background-color var(--transition-fast) var(--transition-ease, ease), color var(--transition-fast) var(--transition-ease, ease); }
  /* Trimmed to its capitals as Done's label is, so the two words share a baseline. */
  .snooze span { text-box: trim-both cap alphabetic; }
  /* Outranks the resting colors of `.text-action`. */
  :global(:root:root) .snooze:hover { background: var(--bg-surface-hover); color: var(--text-primary); }
  .elsewhere { display: flex; flex-wrap: wrap; align-items: baseline; column-gap: var(--space-group); margin: 0; color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .guide { align-self: center; color: var(--link-ink); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .state { display: flex; align-items: center; gap: var(--space-2); margin: 0; color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
</style>
