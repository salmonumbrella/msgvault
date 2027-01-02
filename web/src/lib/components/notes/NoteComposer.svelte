<script module lang="ts">
  import { SvelteSet } from 'svelte/reactivity';

  /** People a save is under way for, shared by every mounted composer. */
  export const savingNotes = new SvelteSet<number>();
</script>

<script lang="ts">
  import { Button, DatePicker, debounce, formatShortcutKeys, isComposingKey, KbdBadge, SegmentedControl, TextInput, todayStr } from '@kenn-io/kit-ui';
  import { onDestroy, tick, untrack } from 'svelte';
  import type { APIClient } from '../../api/client';
  import { createDayEntry, createPersonReminder } from '../../api/generated/api/api';
  import { errorMessage } from '../../api/session.svelte';
  import { textDraft } from '../../drafts';
  import { dayHeading } from '../../timeline/format';
  import InlineNotice from '../common/InlineNotice.svelte';
  import NoteBodyField from './NoteBodyField.svelte';
  import { NOTE_KINDS, type NoteKind } from './kinds';

  let { client, personID, onAnnounce, onCapture }:
    { client: APIClient; personID: number; onAnnounce?: (message: string) => void; onCapture?: (entryID: number) => void } = $props();

  const draft = (field: string) => textDraft('note', String(untrack(() => personID)), field);
  const drafts = { body: draft('body'), followUp: draft('follow-up'), kind: draft('kind'), date: draft('date') };
  // A picked date belongs to its note's text, so without any it must not date a later note.
  if (!drafts.body.read().trim()) drafts.date.clear();
  // The stored draft is the only copy of the text, so every mounted composer shows the same.
  const body = $derived(drafts.body.read());
  const followUp = $derived(drafts.followUp.read());
  const kind = $derived(drafts.kind.read('note') as NoteKind);
  const pickedDate = $derived(drafts.date.read());
  const saving = $derived(savingNotes.has(personID));
  let failure = $state<{ message: string; details?: string }>();
  /** What the last save did, and the note it wrote, until typing starts. */
  let saved = $state<{ text: string; entryID?: number }>();
  /** The date the follow-up line reads as. */
  let due = $state('');
  let followUpEl = $state<HTMLInputElement>();
  let composerEl = $state<HTMLDivElement>();
  // Re-read as the owner types, so a page left open past midnight shows and saves the same day.
  const today = $derived.by(() => {
    void body;
    void followUp;
    return todayStr();
  });

  const dateLabel = (date: string) => dayHeading(date, today.slice(0, 4));

  const preview = debounce(async () => {
    const text = followUp.trim();
    if (!text) return;
    // The preview is optional: Save reads the line again and reports what is wrong.
    const result = await createPersonReminder({ id: personID }, { text, today }, { dry_run: true }, client).catch(() => undefined);
    // The composer may be gone by now, so this reads the draft, not the derived copy.
    if (text === drafts.followUp.read().trim()) due = result?.data?.due_date ?? '';
  }, 300);
  $effect(() => {
    void followUp;
    void today;
    due = '';
    preview();
  });
  onDestroy(preview.cancel);

  function setBody(value: string): void {
    if (value === body) return;
    saved = undefined;
    drafts.body.write(value);
  }

  function setFollowUp(value: string): void {
    saved = undefined;
    drafts.followUp.write(value);
  }

  async function save(): Promise<void> {
    if (saving) return;
    const id = personID;
    const text = body.trim();
    const line = followUp.trim();
    const note = { kind, body: text };
    const date = pickedDate || today;
    saved = undefined;
    failure = text || line ? undefined : { message: 'Write a note or a follow-up.' };
    if (failure) return;
    const sent = Object.values(drafts).map((stored) => ({ stored, value: stored.read() }));
    savingNotes.add(id);
    let undated = false;
    try {
      if (line) {
        // One request stores the reminder and its note, or neither.
        const { data, error } = await createPersonReminder({ id }, { text: line, today, source_entry: text ? { date, ...note } : undefined }, undefined, client);
        undated = error?.error === 'reminder_date_missing';
        if (!data) throw new Error(errorMessage(error, ''));
        saved = { text: `Follow-up set for ${dateLabel(data.due_date)}`, entryID: data.source_entry_id };
      } else {
        const { data, error } = await createDayEntry({ date }, { ...note, person_ids: [id] }, client);
        if (!data) throw new Error(errorMessage(error, ''));
        saved = { text: 'Note saved', entryID: data.id };
      }
      // Another tab may have typed during the request, so only what was sent goes.
      for (const { stored, value } of sent) if (stored.read() === value) stored.clear();
      onAnnounce?.(saved.text);
    } catch (cause) {
      failure = undated ? { message: 'Add a date to the follow-up, such as "Friday".' } : {
        message: `Couldn't save the ${!line ? 'note' : text ? 'note or the follow-up' : 'follow-up'}`,
        details: cause instanceof Error ? cause.message : undefined,
      };
    } finally {
      savingNotes.delete(id);
      await tick();
      // Disabling the fields and the button for the request dropped focus to the page.
      if (undated) followUpEl?.focus();
      else if (document.activeElement === document.body) composerEl?.querySelector('textarea')?.focus();
    }
  }

  function keydown(event: KeyboardEvent): void {
    if (event.key !== 'Enter' || !(event.metaKey || event.ctrlKey) || isComposingKey(event)) return;
    event.preventDefault();
    void save();
  }
</script>

<!-- svelte-ignore a11y_no_noninteractive_element_interactions -- Mod+Enter saves from any field in the group. -->
<div bind:this={composerEl} class="composer" data-form role="group" aria-label="New note" onkeydown={keydown}>
  <NoteBodyField {client} {personID} bind:value={() => body, setBody} placeholder="Write a note…" disabled={saving} />
  <div class="follow-up">
    <TextInput bind:inputEl={followUpEl} bind:value={() => followUp, setFollowUp} ariaLabel="Follow-up" block disabled={saving}
      placeholder={'Follow-up, such as "Send the deck next Tuesday"'} />
    {#if due && followUp.trim()}<span class="muted">{dateLabel(due)}</span>{/if}
  </div>
  <div class="footer">
    <SegmentedControl ariaLabel="Note kind" options={NOTE_KINDS} value={kind} disabled={saving}
      onchange={(value) => drafts.kind.write(value)} />
    <DatePicker ariaLabel="Note date" value={pickedDate || today} maxDate={today} disabled={saving}
      onchange={(value) => { if (!saving) drafts.date.write(value); }} />
    <div class="save">
      <KbdBadge keys={formatShortcutKeys('mod+enter')} />
      <Button label="Save" ariaLabel="Save note" surface="solid" tone="info" disabled={saving} onclick={() => void save()} />
    </div>
  </div>
  {#if failure}<InlineNotice message={failure.message} details={failure.details} />{/if}
  {#if saved}
    {@const entryID = saved.entryID}
    <div class="saved">
      <p class="muted">{saved.text}</p>
      {#if entryID && onCapture}<Button label="Capture details" class="text-action" size="sm" onclick={() => onCapture(entryID)} />{/if}
    </div>
  {/if}
</div>

<style>
  .composer { display: flex; min-width: 0; flex-direction: column; gap: var(--space-group); }
  .follow-up { display: flex; align-items: center; gap: var(--space-group); }
  .follow-up :global(.kit-text-input) { min-width: 0; flex: 1; }
  .muted { flex: none; margin: 0; color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .saved { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-group); }
  .footer { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-group); }
  .save { display: flex; align-items: center; gap: var(--space-group); margin-left: auto; }
  @media (max-width: 640px) {
    /* The example stays whole beside the field's 16px text. */
    .follow-up :global(input::placeholder) { font-size: var(--type-meta-size); }
    .save { flex-basis: 100%; justify-content: flex-end; }
  }
</style>
