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

  let { client, personID, onSaved, onAnnounce }:
    { client: APIClient; personID: number; onSaved?: () => void; onAnnounce?: (message: string) => void } = $props();

  const draft = (field: string) => textDraft('note', String(untrack(() => personID)), field);
  const drafts = { body: draft('body'), followUp: draft('follow-up'), kind: draft('kind'), date: draft('date') };
  let body = $state(drafts.body.read());
  let followUp = $state(drafts.followUp.read());
  let kind = $state(drafts.kind.read('note') as NoteKind);
  // A picked date belongs to its note's text, so without any it must not date a later note.
  if (!drafts.body.read().trim()) drafts.date.clear();
  let pickedDate = $state(drafts.date.read());
  let saving = $state(false);
  let failure = $state<{ message: string; details?: string }>();
  let saved = $state('');
  /** The date the follow-up line reads as. */
  let due = $state('');
  let followUpEl = $state<HTMLInputElement>();
  /** The note a follow-up that failed to save belongs to. */
  let sourceEntryID: number | undefined;

  const dateLabel = (date: string) => dayHeading(date, todayStr().slice(0, 4));
  const readFollowUp = (text: string) => createPersonReminder({ id: personID }, { text, today: todayStr() }, { dry_run: true }, client);

  const preview = debounce(async () => {
    const text = followUp.trim();
    if (!text) return;
    // The preview is optional: Save reads the line again and reports what is wrong.
    const result = await readFollowUp(text).catch(() => undefined);
    if (text === followUp.trim()) due = result?.data?.due_date ?? '';
  }, 300);
  preview();
  onDestroy(preview.cancel);

  function setBody(value: string): void {
    if (value === body) return;
    body = value;
    sourceEntryID = undefined;
    saved = '';
    drafts.body.write(value);
  }

  function setFollowUp(value: string): void {
    followUp = value;
    saved = '';
    if (!value.trim()) due = '';
    drafts.followUp.write(value);
    preview();
  }

  async function save(): Promise<void> {
    if (saving) return;
    const text = body.trim();
    const line = followUp.trim();
    saved = '';
    failure = text || line ? undefined : { message: 'Write a note or a follow-up.' };
    if (failure) return;
    saving = true;
    let undated = false;
    let message = text ? "Couldn't save the note or the follow-up" : "Couldn't save the follow-up";
    try {
      if (line) {
        // Read the date first, so an undated follow-up leaves nothing half saved.
        const check = await readFollowUp(line);
        undated = check.error?.error === 'reminder_date_missing';
        if (undated) {
          failure = { message: 'Add a date to the follow-up, such as "Friday".' };
          return;
        }
        if (!check.data) throw new Error(errorMessage(check.error, ''));
      }
      if (text) {
        message = "Couldn't save the note";
        const { data, error } = await createDayEntry({ date: pickedDate || todayStr() }, { body: text, kind, person_ids: [personID] }, client);
        if (!data) throw new Error(errorMessage(error, ''));
        sourceEntryID = line ? data.id : undefined;
        body = '';
        kind = 'note';
        pickedDate = '';
        // Leaving and coming back during a slow save can leave a newer draft here.
        if (drafts.body.read().trim() === text) {
          drafts.body.clear();
          drafts.kind.clear();
          drafts.date.clear();
        }
        onSaved?.();
      }
      if (line) {
        message = "Couldn't save the follow-up";
        const { data, error, response } = await createPersonReminder({ id: personID }, { text: line, today: todayStr(), source_entry_id: sourceEntryID }, undefined, client);
        if (!data) {
          // The note is gone, so the next try saves the follow-up on its own.
          if (response.status === 404) sourceEntryID = undefined;
          throw new Error(errorMessage(error, ''));
        }
        sourceEntryID = undefined;
        followUp = '';
        due = '';
        if (drafts.followUp.read().trim() === line) drafts.followUp.clear();
        saved = `Follow-up set for ${dateLabel(data.due_date)}`;
      }
      onAnnounce?.(saved || 'Note saved');
    } catch (cause) {
      failure = { message, details: cause instanceof Error ? cause.message : undefined };
    } finally {
      saving = false;
      if (undated) {
        await tick();
        followUpEl?.focus();
      }
    }
  }

  function keydown(event: KeyboardEvent): void {
    if (event.key !== 'Enter' || !(event.metaKey || event.ctrlKey) || isComposingKey(event)) return;
    event.preventDefault();
    void save();
  }
</script>

<!-- svelte-ignore a11y_no_noninteractive_element_interactions -- Mod+Enter saves from any field in the group. -->
<div class="composer" data-form role="group" aria-label="New note" onkeydown={keydown}>
  <NoteBodyField {client} {personID} bind:value={() => body, setBody} placeholder="Write a note…" disabled={saving} />
  <div class="follow-up">
    <TextInput bind:inputEl={followUpEl} bind:value={() => followUp, setFollowUp} ariaLabel="Follow-up" block disabled={saving}
      placeholder={'Follow-up, such as "Send the deck next Tuesday"'} />
    {#if due}<span class="muted">{dateLabel(due)}</span>{/if}
  </div>
  <div class="footer">
    <SegmentedControl ariaLabel="Note kind" options={NOTE_KINDS} value={kind} disabled={saving}
      onchange={(value) => { kind = value as NoteKind; drafts.kind.write(value); }} />
    <DatePicker ariaLabel="Note date" value={pickedDate || todayStr()} maxDate={todayStr()} disabled={saving}
      onchange={(value) => { pickedDate = value; drafts.date.write(value); }} />
    <div class="save">
      <KbdBadge keys={formatShortcutKeys('mod+enter')} />
      <Button label="Save" ariaLabel="Save note" surface="solid" tone="info" disabled={saving} onclick={() => void save()} />
    </div>
  </div>
  {#if failure}<InlineNotice message={failure.message} details={failure.details} />{/if}
  {#if saved}<p class="muted">{saved}</p>{/if}
</div>

<style>
  .composer { display: flex; min-width: 0; flex-direction: column; gap: var(--space-group); }
  .follow-up { display: flex; align-items: center; gap: var(--space-group); }
  .follow-up :global(.kit-text-input) { min-width: 0; flex: 1; }
  .muted { flex: none; margin: 0; color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .footer { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-group); }
  .save { display: flex; align-items: center; gap: var(--space-group); margin-left: auto; }
  @media (max-width: 640px) {
    /* The example stays whole beside the field's 16px text. */
    .follow-up :global(input::placeholder) { font-size: var(--type-meta-size); }
    .save { flex-basis: 100%; justify-content: flex-end; }
  }
</style>
