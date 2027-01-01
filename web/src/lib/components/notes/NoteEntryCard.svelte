<script lang="ts">
  import { ConfirmDialog, IconButton, ImagePreview, isComposingKey, SegmentedControl } from '@kenn-io/kit-ui';
  import XIcon from '@lucide/svelte/icons/x';
  import type { APIClient } from '../../api/client';
  import { deleteDayEntry, deleteDayEntryFile, updateDayEntry } from '../../api/generated/api/api';
  import type { DailyNoteEntry, DailyNoteEntryFile, NoteTarget, UpdateDailyNoteEntryRequest } from '../../api/generated/models';
  import { errorMessage } from '../../api/session.svelte';
  import { noteSegments } from '../../notes/body';
  import { civilDateLabel } from '../../timeline/format';
  import { formatBytes } from '../../util/format';
  import Dialog from '../common/Dialog.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import DetailRow from '../people/DetailRow.svelte';
  import NoteBodyField from './NoteBodyField.svelte';
  import { NOTE_KINDS, type NoteKind } from './kinds';

  interface Props {
    client: APIClient;
    personID: number;
    entry: DailyNoteEntry;
    /** Names for the people entries are about. */
    people?: NoteTarget[];
    /** The row's label column, such as the entry's date. */
    label?: string;
    onOpenPerson?: (id: number) => void;
    /** After an edit or a delete. */
    onChanged: () => void;
  }
  let { client, personID, entry, people = [], label, onOpenPerson, onChanged }: Props = $props();

  const mentionedIn = (text: string) => new Set(noteSegments(text).flatMap((segment) => segment.kind === 'mention' ? [segment.personID] : []));
  const segments = $derived(noteSegments(entry.body));
  const mentioned = $derived(mentionedIn(entry.body));
  const kindLabel = $derived(NOTE_KINDS.find((option) => option.value === entry.kind)?.label ?? entry.kind);
  // The person whose page the entry was written on, when this page only has it through a mention.
  const via = $derived.by(() => {
    const [id, ...others] = entry.person_ids.filter((target) => !mentioned.has(target));
    if (!mentioned.has(personID) || id === undefined || others.length) return undefined;
    return { id, name: people.find((person) => person.id === id)?.display_name || `Person ${id}` };
  });
  const name = $derived(`${kindLabel.toLowerCase()} from ${civilDateLabel(entry.local_date)}`);

  const fileURL = (file: DailyNoteEntryFile) => `/api/v1/days/entries/files/${file.id}/content`;
  const images = $derived(entry.files.filter((file) => file.mime_type.startsWith('image/')));
  const documents = $derived(entry.files.filter((file) => !file.mime_type.startsWith('image/')));

  let editing = $state(false);
  let removing = $state<DailyNoteEntryFile>();
  let deleting = $state(false);
  let body = $state('');
  let kind = $state<NoteKind>('note');
  let busy = $state(false);
  let failure = $state('');
  // The entry as the dialog opened on it. Only what differs from it is sent, so other edits stay.
  let opened: { entry: DailyNoteEntry; mentioned: Set<number> };

  function edit(): void {
    opened = { entry, mentioned };
    body = entry.body;
    kind = entry.kind;
    failure = '';
    editing = true;
  }

  async function run(request: () => Promise<{ error?: unknown; response: Response }>): Promise<void> {
    busy = true;
    failure = '';
    try {
      const { error, response } = await request();
      if (!response.ok) throw new Error(errorMessage(error, `The request failed (${response.status}).`));
      editing = deleting = false;
      removing = undefined;
      onChanged();
    } catch (cause) {
      failure = errorMessage(cause, 'The request failed.');
    } finally {
      busy = false;
    }
  }

  async function save(): Promise<void> {
    const change: UpdateDailyNoteEntryRequest = {};
    if (kind !== opened.entry.kind) change.kind = kind;
    if (body.trim() !== opened.entry.body) {
      // Only a removed mention takes a person off; else the server keeps the current ones. A note keeps one.
      change.body = body.trim();
      const kept = opened.entry.person_ids.filter((id) => !opened.mentioned.has(id) || mentionedIn(body).has(id));
      if (kept.length < opened.entry.person_ids.length) change.person_ids = kept.length ? kept : [personID];
    }
    // The server refuses an edit that changes nothing.
    if (Object.keys(change).length) await run(() => updateDayEntry({ id: entry.id }, change, client));
    else editing = false;
  }

  function keydown(event: KeyboardEvent): void {
    if (event.key !== 'Enter' || !(event.metaKey || event.ctrlKey) || isComposingKey(event)) return;
    event.preventDefault();
    if (!busy && body.trim()) void save();
  }
</script>

<DetailRow {label} actionLabel={name} menu={[
  { label: 'Edit', onselect: edit },
  { label: 'Delete', danger: true, onselect: () => { failure = ''; deleting = true; } },
]}>
  <div class="meta">{kindLabel}{#if via}{' · '}<button type="button" data-link class="kit-control-states inline" onclick={() => onOpenPerson?.(via.id)}>via {via.name}</button>{/if}</div>
  <div class="body">{#each segments as segment}{#if segment.kind === 'text'}{segment.text}{:else if segment.kind === 'link'}<a href={segment.url} target="_blank" rel="noopener noreferrer">{segment.url}</a>{:else if entry.person_ids.includes(segment.personID)}<button type="button" data-link class="kit-control-states inline" onclick={() => onOpenPerson?.(segment.personID)}>@{segment.label}</button>{:else}@{segment.label}{/if}{/each}</div>
  {#if entry.files.length}
    <div class="files">
      {#each images as file (file.id)}
        <div class="file image"><div><ImagePreview src={fileURL(file)} alt={file.filename} maxHeight="240px" /></div>{@render remove(file)}</div>
      {/each}
      {#each documents as file (file.id)}
        <div class="file"><div><a href={fileURL(file)} download={file.filename}>{file.filename}</a> <span class="size">{formatBytes(file.size_bytes)}</span></div>{@render remove(file)}</div>
      {/each}
    </div>
  {/if}
</DetailRow>

{#snippet remove(file: DailyNoteEntryFile)}
  <IconButton ariaLabel={`Remove ${file.filename}`} onclick={() => { failure = ''; removing = file; }}>
    <XIcon size="14" aria-hidden="true" />
  </IconButton>
{/snippet}

{#if editing}
  <Dialog title="Edit note" onclose={() => editing = false} primaryLabel="Save" primaryDisabled={!body.trim()} {busy} onprimary={() => void save()}>
    <div class="fields" role="presentation" onkeydown={keydown}>
      <NoteBodyField {client} {personID} bind:value={body} disabled={busy} />
      <SegmentedControl ariaLabel="Note kind" options={NOTE_KINDS} value={kind} disabled={busy} onchange={(value) => kind = value as NoteKind} />
    </div>
    {#snippet notice()}{#if failure}<InlineNotice message="Couldn't save the changes" details={failure} />{/if}{/snippet}
  </Dialog>
{/if}
<ConfirmDialog open={deleting} title="Delete this note?" message={`It's removed from every page that shows it${entry.files.length ? ', with its files' : ''}. A follow-up saved with it stays.`} confirmLabel="Delete note" busyLabel="Deleting…" {busy} error={failure ? `Couldn't delete the note. ${failure}` : undefined}
  onconfirm={() => void run(() => deleteDayEntry({ id: entry.id }, client))} oncancel={() => deleting = false} />
<ConfirmDialog open={!!removing} title="Remove this file?" message={`${removing?.filename} is removed from this note on every page that shows it.`} confirmLabel="Remove file" busyLabel="Removing…" {busy} error={failure ? `Couldn't remove the file. ${failure}` : undefined}
  onconfirm={() => void run(() => deleteDayEntryFile({ id: removing!.id }, client))} oncancel={() => removing = undefined} />

<style>
  .meta { color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .body { white-space: pre-wrap; }
  /* The files reach the row's edge, so every × is in the menu's column. */
  .files { display: flex; flex-direction: column; gap: var(--space-group); margin: var(--space-group) calc(-1 * (var(--control-h) + var(--space-group))) 0 0; }
  .file { display: flex; align-items: center; gap: var(--space-group); }
  .file > div { min-width: 0; flex: 1; }
  .file.image { align-items: flex-start; }
  .size { color: var(--text-muted); font-size: var(--type-meta-size); }
  /* On a phone they start under the date too. */
  @media (max-width: 640px) {
    .files { margin-left: calc(-1 * (var(--detail-label-width) + var(--space-group))); }
  }
  /* Words in a line of text keep the line's height on touch screens too. */
  .inline.inline.inline { min-height: 0; }
  .fields { display: flex; flex-direction: column; align-items: flex-start; gap: var(--space-group); }
</style>
