<script lang="ts">
  import { ConfirmDialog, isComposingKey, SegmentedControl } from '@kenn-io/kit-ui';
  import type { APIClient } from '../../api/client';
  import { deleteDayEntry, updateDayEntry } from '../../api/generated/api/api';
  import type { DailyNoteEntry, NoteTarget, UpdateDailyNoteEntryRequest } from '../../api/generated/models';
  import { errorMessage } from '../../api/session.svelte';
  import { noteSegments } from '../../notes/body';
  import { civilDateLabel } from '../../timeline/format';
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

  let editing = $state(false);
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
  <div class="body">{#each segments as segment}{#if segment.kind === 'text'}{segment.text}{:else if segment.kind === 'link'}{@const title = entry.link_titles?.[segment.url]}<a href={segment.url} class:titled={title} title={title ? segment.url : undefined} target="_blank" rel="noopener noreferrer">{#if title}<bdi>{title}</bdi><span class="meta">{new URL(segment.url).host}</span>{:else}{segment.url}{/if}</a>{:else if entry.person_ids.includes(segment.personID)}<button type="button" data-link class="kit-control-states inline" onclick={() => onOpenPerson?.(segment.personID)}>@{segment.label}</button>{:else}@{segment.label}{/if}{/each}</div>
</DetailRow>

{#if editing}
  <Dialog title="Edit note" onclose={() => editing = false} primaryLabel="Save" primaryDisabled={!body.trim()} {busy} onprimary={() => void save()}>
    <div class="fields" role="presentation" onkeydown={keydown}>
      <NoteBodyField {client} {personID} bind:value={body} disabled={busy} />
      <SegmentedControl ariaLabel="Note kind" options={NOTE_KINDS} value={kind} disabled={busy} onchange={(value) => kind = value as NoteKind} />
    </div>
    {#snippet notice()}{#if failure}<InlineNotice message="Couldn't save the changes" details={failure} />{/if}{/snippet}
  </Dialog>
{/if}
<ConfirmDialog open={deleting} title="Delete this note?" message="It's removed from every page that shows it. A follow-up saved with it stays." confirmLabel="Delete note" busyLabel="Deleting…" {busy} error={failure ? `Couldn't delete the note. ${failure}` : undefined}
  onconfirm={() => void run(() => deleteDayEntry({ id: entry.id }, client))} oncancel={() => deleting = false} />

<style>
  .meta { color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .body { white-space: pre-wrap; }
  .titled { display: inline-flex; flex-direction: column; max-width: 100%; vertical-align: top; text-decoration: none; }
  .titled bdi { text-decoration: underline; }
  /* Words in a line of text keep the line's height on touch screens too. */
  .inline.inline.inline { min-height: 0; }
  .fields { display: flex; flex-direction: column; align-items: flex-start; gap: var(--space-group); }
</style>
