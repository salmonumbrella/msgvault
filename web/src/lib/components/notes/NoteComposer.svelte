<script module lang="ts">
  import { SvelteSet } from 'svelte/reactivity';

  /** People a save is under way for, shared by every mounted composer. */
  export const savingNotes = new SvelteSet<number>();

  /** A file chosen for a note; `entryID` is set once that note is saved. */
  export interface WaitingFile { file: File; entryID?: number; error?: string }
  /** Files not attached yet, by person. They stay when the composer is gone. */
  export const waitingFiles = $state<Record<number, WaitingFile[]>>({});

  // The server's rules, checked here so a refused file is never sent.
  const TYPES = ['.pdf', '.png', '.jpg', '.jpeg', '.gif', '.webp', '.txt', '.md', '.csv'];
  const MAX_FILE_BYTES = 50 << 20;
</script>

<script lang="ts">
  import { Button, DatePicker, debounce, formatShortcutKeys, IconButton, isComposingKey, KbdBadge, SegmentedControl, TextInput, todayStr } from '@kenn-io/kit-ui';
  import PaperclipIcon from '@lucide/svelte/icons/paperclip';
  import XIcon from '@lucide/svelte/icons/x';
  import { onDestroy, tick, untrack } from 'svelte';
  import type { APIClient } from '../../api/client';
  import { addDayEntryFile, createDayEntry, createPersonReminder } from '../../api/generated/api/api';
  import { errorMessage } from '../../api/session.svelte';
  import { textDraft } from '../../drafts';
  import { dayHeading } from '../../timeline/format';
  import { formatBytes } from '../../util/format';
  import InlineNotice from '../common/InlineNotice.svelte';
  import NoteBodyField from './NoteBodyField.svelte';
  import { NOTE_KINDS, type NoteKind } from './kinds';

  let { client, personID, onAnnounce }:
    { client: APIClient; personID: number; onAnnounce?: (message: string) => void } = $props();

  const draft = (field: string) => textDraft('note', String(untrack(() => personID)), field);
  const drafts = { body: draft('body'), followUp: draft('follow-up'), kind: draft('kind'), date: draft('date') };
  const unsent = () => (waitingFiles[personID] ?? []).filter((item) => item.entryID === undefined);
  // A picked date belongs to its note's text or files, so without either it must not date a later note.
  if (!drafts.body.read().trim() && !unsent().length) drafts.date.clear();
  // The stored draft is the only copy of the text, so every mounted composer shows the same.
  const body = $derived(drafts.body.read());
  const followUp = $derived(drafts.followUp.read());
  const kind = $derived(drafts.kind.read('note') as NoteKind);
  const pickedDate = $derived(drafts.date.read());
  const saving = $derived(savingNotes.has(personID));
  const files = $derived(waitingFiles[personID] ?? []);
  let fileInput = $state<HTMLInputElement>();
  let dragging = $state(false);
  let failure = $state<{ message: string; details?: string }>();
  let saved = $state('');
  /** The date the follow-up line reads as. */
  let due = $state('');
  let followUpEl = $state<HTMLInputElement>();
  let composerEl = $state<HTMLDivElement>();
  // Re-read as the owner types or adds files, so a page left open past midnight shows and saves the same day.
  const today = $derived.by(() => {
    void body;
    void followUp;
    void files;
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
    saved = '';
    drafts.body.write(value);
  }

  function setFollowUp(value: string): void {
    saved = '';
    drafts.followUp.write(value);
  }

  function addFiles(chosen: Iterable<File>): void {
    saved = '';
    failure = undefined;
    const added: WaitingFile[] = [];
    for (const file of chosen) {
      if (!TYPES.includes(file.name.slice(file.name.lastIndexOf('.')).toLowerCase())) {
        failure = { message: 'Only PDF, PNG, JPEG, GIF, WebP, text, Markdown and CSV files can be attached.' };
      } else if (file.size > MAX_FILE_BYTES) failure = { message: 'Files must be 50 MB or smaller.' };
      else added.push({ file });
    }
    waitingFiles[personID] = [...files, ...added];
  }

  function chooseFiles(event: Event): void {
    const input = event.currentTarget as HTMLInputElement;
    addFiles(input.files ?? []);
    // Choosing the same file again must count as a change.
    input.value = '';
  }

  function paste(event: ClipboardEvent): void {
    const pasted = [...(event.clipboardData?.files ?? [])];
    const text = event.clipboardData?.getData('text/plain');
    // A spreadsheet copies a picture of its cells beside their text. That stays a text paste.
    if (saving || !pasted.length || (text && !pasted.some((file) => text.includes(file.name)))) return;
    event.preventDefault();
    addFiles(pasted);
  }

  function dragover(event: DragEvent): void {
    if (!event.dataTransfer?.types.includes('Files')) return;
    event.preventDefault();
    dragging = !saving;
  }

  function dragleave(event: DragEvent): void {
    if (!composerEl?.contains(event.relatedTarget as Node | null)) dragging = false;
  }

  function drop(event: DragEvent): void {
    if (!event.dataTransfer?.types.includes('Files')) return;
    event.preventDefault();
    dragging = false;
    if (!saving) addFiles(event.dataTransfer.files);
  }

  function forget(id: number, item: WaitingFile): void {
    waitingFiles[id] = (waitingFiles[id] ?? []).filter((other) => other !== item);
  }

  /** Sends one file to its saved note; a failure stays on the file. */
  async function attach(id: number, item: WaitingFile): Promise<void> {
    item.error = undefined;
    try {
      const { data, error } = await addDayEntryFile({ id: item.entryID! }, { file: item.file }, client);
      if (!data) throw new Error(errorMessage(error, 'The request failed.'));
      forget(id, item);
    } catch (cause) {
      item.error = errorMessage(cause, 'The request failed.');
    }
  }

  async function retry(item: WaitingFile): Promise<void> {
    if (saving) return;
    const id = personID;
    savingNotes.add(id);
    await attach(id, item);
    savingNotes.delete(id);
  }

  async function save(): Promise<void> {
    if (saving) return;
    const id = personID;
    const chosen = unsent();
    const text = body.trim() || (chosen.length ? 'Attached files' : '');
    const line = followUp.trim();
    const note = { kind, body: text };
    const date = pickedDate || today;
    saved = '';
    failure = text || line ? undefined : { message: 'Write a note or a follow-up.' };
    if (failure) return;
    const sent = Object.values(drafts).map((stored) => ({ stored, value: stored.read() }));
    savingNotes.add(id);
    let undated = false;
    let entryID: number | undefined;
    try {
      if (line) {
        // One request stores the reminder and its note, or neither.
        const { data, error } = await createPersonReminder({ id }, { text: line, today, source_entry: text ? { date, ...note } : undefined }, undefined, client);
        undated = error?.error === 'reminder_date_missing';
        if (!data) throw new Error(errorMessage(error, ''));
        saved = `Follow-up set for ${dateLabel(data.due_date)}`;
        entryID = data.source_entry_id;
      } else {
        const { data, error } = await createDayEntry({ date }, { ...note, person_ids: [id] }, client);
        if (!data) throw new Error(errorMessage(error, ''));
        entryID = data.id;
      }
      // Another tab may have typed during the request, so only what was sent goes.
      for (const { stored, value } of sent) if (stored.read() === value) stored.clear();
      onAnnounce?.(saved || 'Note saved');
      // The drafts are gone first, so a file that fails can't get the note saved twice.
      for (const item of chosen) item.entryID = entryID;
      for (const item of chosen) await attach(id, item);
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

<!-- svelte-ignore a11y_no_noninteractive_element_interactions -- Mod+Enter saves from any field in the group, and files drop on it. -->
<div bind:this={composerEl} class="composer" class:dragging data-form role="group" aria-label="New note" onkeydown={keydown}
  ondragover={dragover} ondragleave={dragleave} ondrop={drop}>
  <NoteBodyField {client} {personID} bind:value={() => body, setBody} placeholder="Write a note…" disabled={saving} onpaste={paste} />
  <div class="follow-up">
    <TextInput bind:inputEl={followUpEl} bind:value={() => followUp, setFollowUp} ariaLabel="Follow-up" block disabled={saving}
      placeholder={'Follow-up, such as "Send the deck next Tuesday"'} />
    {#if due && followUp.trim()}<span class="muted">{dateLabel(due)}</span>{/if}
  </div>
  {#if files.length}
    <ul class="files" aria-label="Files to attach">
      {#each files as item}
        <li class:failed={item.error}>
          {#if item.error}
            <div class="notice">
              <InlineNotice message={`Couldn't attach ${item.file.name}`} actionLabel="Retry" onaction={() => void retry(item)}><span>{item.error}</span></InlineNotice>
            </div>
          {:else}
            <span class="name">{item.file.name}</span><span class="muted">{formatBytes(item.file.size)}</span>
          {/if}
          <IconButton ariaLabel={`Remove ${item.file.name}`} disabled={saving} onclick={() => forget(personID, item)}>
            <XIcon size="14" aria-hidden="true" />
          </IconButton>
        </li>
      {/each}
    </ul>
  {/if}
  <div class="footer">
    <SegmentedControl ariaLabel="Note kind" options={NOTE_KINDS} value={kind} disabled={saving}
      onchange={(value) => drafts.kind.write(value)} />
    <DatePicker ariaLabel="Note date" value={pickedDate || today} maxDate={today} disabled={saving}
      onchange={(value) => { if (!saving) drafts.date.write(value); }} />
    <IconButton ariaLabel="Attach a file" disabled={saving} onclick={() => fileInput?.click()}>
      <PaperclipIcon size="14" aria-hidden="true" />
    </IconButton>
    <input bind:this={fileInput} type="file" multiple accept={TYPES.join(',')} hidden onchange={chooseFiles} />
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
  .composer.dragging { border-radius: var(--radius-md); outline: var(--focus-ring); outline-offset: var(--space-tight); }
  .files { display: flex; flex-direction: column; gap: var(--space-tight); margin: 0; padding: 0; list-style: none; }
  .files li { display: flex; align-items: center; gap: var(--space-tight); }
  .name { min-width: 0; overflow-wrap: anywhere; }
  .files li :global(.kit-icon-button) { margin-left: auto; }
  .notice { min-width: 0; flex: 1; }
  /* A failed file's notice spans the fields. Its × sits inside, in the other rows' column, level with Retry. */
  .files li.failed { position: relative; }
  .files li.failed :global(.kit-icon-button) { position: absolute; top: calc(var(--space-box) + var(--border-width)); right: 0; }
  .files li.failed :global(.kit-notice.kit-notice) { padding-right: calc(var(--control-h) + var(--space-group)); }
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
