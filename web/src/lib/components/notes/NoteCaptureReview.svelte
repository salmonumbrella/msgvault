<script module lang="ts">
  import type { captureDayEntry } from '../../api/generated/api/api';

  /** Reads under way, so reopening a dialog joins one instead of paying for another. */
  const reading = new Map<string, ReturnType<typeof captureDayEntry>>();
</script>

<script lang="ts">
  import { Button, Checkbox, DatePicker, monthLabels, NumberInput, Spinner, TextInput } from '@kenn-io/kit-ui';
  import { onMount, untrack } from 'svelte';
  import type { APIClient } from '../../api/client';
  import { captureDayEntry as capture, decideNoteCapture, getSettingsPeopleInference, listDirectoryPeople, listPersonNoteCaptures } from '../../api/generated/api/api';
  import type { AttributeDefinition, NoteCapture, NoteCaptureDecision, NoteCaptureItem, NoteCaptureProposal, NoteTarget, Preset } from '../../api/generated/models';
  import { errorMessage } from '../../api/session.svelte';
  import { attributeTextLength, trimAttributeText } from '../../directory/attribute-text';
  import { formatPartialDate, isTextProfileDate, monthDayText, profileDateError, readablePartialDate } from '../../directory/dates';
  import { DATE_LABELS } from '../../directory/labels';
  import Dialog from '../common/Dialog.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import PersonPicker from '../common/PersonPicker.svelte';
  import { displayAttributeValue, editorKind, isRFC3339 } from '../directory/attribute-value';
  import AttributeValueInput from '../directory/AttributeValueInput.svelte';
  import DetailRow from '../people/DetailRow.svelte';
  import DetailSection from '../people/DetailSection.svelte';

  interface Props {
    client: APIClient;
    personID: number;
    entryID: number;
    definitions: AttributeDefinition[];
    /** People linked to the listed notes, to name who a mention was saved as. */
    people?: NoteTarget[];
    onClose: () => void;
    /** After a save that may have changed the profile or the note. */
    onSaved: () => void;
    onOpenSettings?: (category?: string) => void;
  }
  let { client, personID, entryID, definitions, people = [], onClose, onSaved, onOpenSettings }: Props = $props();

  interface Failure { message: string; steps?: string; sensitiveHint?: boolean; details?: string; actions?: { label: string; onclick: () => void }[] }
  interface Edit { ticked: boolean; proposal: NoteCaptureProposal; personID?: number }

  const SECTIONS = [
    ['attribute', 'Profile fields'], ['date', 'Dates'], ['category', 'Categories'],
    ['reminder', 'Follow-up'], ['contact_frequency', 'Stay in touch'], ['mention', 'People mentioned'],
  ] as const;
  const MONTH = { value_type: 'integer', options: { choices: monthLabels('long').map((label, index) => ({ value: String(index + 1), label })) } } as AttributeDefinition;
  const YES_NO = [{ value: 'true', label: 'Yes' }, { value: 'false', label: 'No' }];
  const PROVIDER_FAILED = "The provider couldn't read this note. The attempt may count toward your budget.";
  const id = $props.id();
  const key = untrack(() => `${personID}:${entryID}`);

  let step = $state<'checking' | 'reading' | 'ready'>('checking');
  let shown = $state<NoteCapture>();
  let edits = $state<Record<number, Edit>>({});
  let failure = $state<Failure>();
  let saving = $state(false);
  let provider = $state('');
  let presets = $state<Preset[]>([]);

  const items = $derived(shown?.items ?? []);
  const pending = $derived(items.filter((item) => item.decision === 'pending'));
  const editable = $derived(step === 'ready' && shown?.status === 'proposed' && pending.length > 0);
  const done = $derived(step === 'ready' && shown?.status === 'reviewed');
  const selected = $derived(pending.filter((item) => edits[item.id]?.ticked).length);
  const invalid = $derived(pending.some((item) => edits[item.id]?.ticked && rowError(edits[item.id]!.proposal)));
  const changed = $derived(done && items.some((item) => item.outcome === 'changed_since_capture'));
  const summary = $derived([['accepted', 'saved'], ['already_present', 'already on the profile'], ['rejected', 'dismissed'], ['failed', 'not saved']]
    .map(([result, word]) => ({ count: items.filter((item) => (item.outcome === 'already_present' ? item.outcome : item.decision) === result).length, word }))
    .filter((part) => part.count).map((part) => `${part.count} ${part.word}`).join(', '));

  function show(next: NoteCapture): void {
    if (next.id !== shown?.id) edits = {};
    for (const item of next.items) edits[item.id] ??= { ticked: item.proposal.kind !== 'mention', proposal: { ...item.proposal } };
    shown = next;
    if (next.items.some((item) => item.proposal.kind === 'contact_frequency')) void loadPresets();
  }

  // The list letter and the provider's name are extras, so the dialog works without them.
  async function loadPresets(): Promise<void> {
    const response = await listDirectoryPeople({ limit: 1 }, client).catch(() => undefined);
    presets = response?.data?.cadence_presets ?? [];
  }
  async function loadProvider(): Promise<void> {
    const response = await getSettingsPeopleInference(client).catch(() => undefined);
    provider = response?.data?.running_name ?? '';
  }

  /** The history is capped, so an undecided capture older than it is found among the proposed ones. */
  async function listed(match: (capture: NoteCapture) => boolean): Promise<NoteCapture | undefined> {
    for (const params of [undefined, { status: 'proposed' }]) {
      const { data, error } = await listPersonNoteCaptures({ id: personID }, params, client);
      if (!data) throw new Error(errorMessage(error, ''));
      const found = data.captures.find(match);
      if (found) return found;
    }
  }

  /** Lists the stored captures. Without `captureID` a note with nothing undecided is read. */
  async function check(captureID?: number): Promise<void> {
    step = 'checking';
    failure = undefined;
    try {
      const found = await listed((item) => captureID ? item.id === captureID
        : item.entry_id === entryID && (item.status === 'proposed' || item.status === 'running'));
      if (found) show(found);
      else if (!captureID) return await read();
    } catch (cause) {
      failure = { message: "Couldn't check for saved suggestions.", details: errorMessage(cause, ''), actions: [{ label: 'Retry', onclick: () => void check(captureID) }] };
    }
    step = 'ready';
  }

  async function read(): Promise<void> {
    step = 'reading';
    shown = undefined;
    failure = undefined;
    void loadProvider();
    let request = reading.get(key);
    if (!request) {
      request = capture({ id: entryID }, { person_id: personID }, client);
      reading.set(key, request);
      void request.finally(() => reading.delete(key)).catch(() => undefined);
    }
    try {
      const { data, error } = await request;
      if (data) show(data);
      else failure = readFailure(error);
    } catch (cause) {
      failure = readFailure(cause);
    }
    step = 'ready';
  }

  /** The server's reason follows its own copy of the message, as a fragment after the colon. */
  function reason(server: string): string {
    const text = server.replace(/^[^:]*: /, '');
    return text && `${text[0]!.toUpperCase()}${text.slice(1)}.`;
  }

  function readFailure(error: unknown): Failure {
    const server = errorMessage(error, '');
    const again = { actions: [{ label: 'Read again', onclick: () => void read() }] };
    const settings = { actions: [{ label: 'Open Settings', onclick: () => { onClose(); onOpenSettings?.('people_catalog'); } }] };
    switch ((error as { error?: string } | undefined)?.error) {
      case 'note_capture_not_configured': return { message: 'No people provider is ready to read notes.', steps: server, ...settings };
      case 'note_capture_source_not_allowed': return { message: "Your provider isn't allowed to read notes yet.", steps: server, sensitiveHint: true, ...settings };
      case 'note_capture_policy_refused': return { message: "Your provider can't read this note.", steps: reason(server), ...settings };
      case 'note_capture_budget_exhausted': return { message: 'This would go over your people budget. Raise it or try again tomorrow.' };
      case 'note_capture_provider_failed': return { message: PROVIDER_FAILED, ...again };
      case 'note_capture_entry_mismatch': return { message: 'The note changed, or is no longer linked to this person.', ...again };
      case 'note_capture_not_found': return { message: 'This note no longer exists.' };
      default: return { message: "Couldn't read this note.", details: server, ...again };
    }
  }

  function decision(item: NoteCaptureItem): NoteCaptureDecision {
    const edit = edits[item.id]!;
    const result: NoteCaptureDecision = { item_id: item.id, accept: edit.ticked };
    if (!edit.ticked) return result;
    if (item.proposal.kind === 'mention') result.person_id = edit.personID;
    else if (JSON.stringify(edit.proposal) !== JSON.stringify(item.proposal)) result.proposal = edit.proposal;
    return result;
  }

  async function save(): Promise<void> {
    const captureID = shown!.id;
    saving = true;
    failure = undefined;
    let status = 0;
    let problem: unknown;
    try {
      const { data, error, response } = await decideNoteCapture({ id: captureID }, { decisions: pending.map(decision) }, client);
      if (data) show(data);
      else [status, problem] = [response.status, error];
    } catch (cause) {
      problem = cause;
    }
    if (problem !== undefined || status) {
      const code = (problem as { error?: string } | undefined)?.error;
      failure = status === 404 ? { message: 'The note or a person you picked no longer exists. Nothing was saved.' } : {
        message: code === 'bad_request' ? "A value doesn't fit its field. Nothing was saved." : "Couldn't finish saving. Rows marked Saved are on the profile.",
        details: errorMessage(problem, ''),
      };
    }
    // A 400 or 404 saves nothing. Anything else may have saved some rows.
    if (status !== 400 && status !== 404) {
      if (failure) {
        const found = await listed((item) => item.id === captureID).catch(() => undefined);
        if (found) show(found);
      }
      onSaved();
    }
    saving = false;
  }

  function definitionFor(slug: string | undefined): AttributeDefinition {
    return definitions.find((definition) => definition.slug === slug)
      ?? { slug, label: slug, value_type: 'text', field_type: 'text', is_sensitive: true } as AttributeDefinition;
  }

  /** Yes/No fields take the choice list. */
  function controlDefinition(definition: AttributeDefinition): AttributeDefinition {
    return editorKind(definition) === 'boolean' ? { ...definition, options: { ...definition.options, choices: YES_NO } } : definition;
  }

  function fieldName(proposal: NoteCaptureProposal): string {
    switch (proposal.kind) {
      case 'attribute': return definitionFor(proposal.slug).label;
      case 'date': return DATE_LABELS[proposal.date_kind ?? ''] ?? (proposal.date_label || 'Date');
      case 'category': return 'Category';
      case 'reminder': return 'Reminder';
      case 'contact_frequency': return definitions.find((definition) => definition.slug === 'contact_frequency')?.label ?? 'Stay in touch';
      default: return proposal.value ?? 'Person';
    }
  }

  /** "2027-05-14", or "--05-14" without a year. */
  const dateString = (proposal: NoteCaptureProposal) => `${proposal.year ? '' : '--'}${formatPartialDate(proposal)}`;
  const listFor = (days: number | undefined) => presets.find((preset) => preset.days === days)?.list;

  function valueText(proposal: NoteCaptureProposal): string {
    switch (proposal.kind) {
      case 'attribute': return displayAttributeValue(controlDefinition(definitionFor(proposal.slug)), { type: 'text', text: proposal.value });
      case 'date': return proposal.year ? readablePartialDate(proposal) : monthDayText(dateString(proposal));
      case 'reminder': return `${proposal.title} · ${readablePartialDate(proposal.due_date)}`;
      case 'contact_frequency': return `Every ${proposal.days} ${proposal.days === 1 ? 'day' : 'days'}`;
      default: return proposal.kind === 'category' ? proposal.value ?? '' : '';
    }
  }

  function rowError(proposal: NoteCaptureProposal): string {
    const text = trimAttributeText((proposal.kind === 'reminder' ? proposal.title : proposal.value) ?? '');
    switch (proposal.kind) {
      case 'attribute': {
        const definition = definitionFor(proposal.slug);
        const limit = definition.options?.max_length;
        if (!text) return 'Enter a value.';
        if (editorKind(definition) === 'timestamp' && !isRFC3339(text)) return 'Enter a time like 2026-08-28T14:30:45Z.';
        return limit && attributeTextLength(text) > limit ? `Use ${limit} characters or fewer.` : '';
      }
      case 'date': {
        const { year, day } = proposal;
        if (!day) return 'Enter a day.';
        if (year !== undefined && (year < 1 || year > 9999)) return 'Year must be between 0001 and 9999.';
        const date = dateString(proposal);
        return profileDateError(date) ?? (isTextProfileDate(date) ? 'This date does not exist. Check the month and day.' : '');
      }
      case 'category': return text ? '' : 'Enter a category.';
      case 'reminder':
        if (!text) return 'Enter a title.';
        if (attributeTextLength(text) > 500) return 'Use 500 characters or fewer.';
        return proposal.due_date ? '' : 'Choose a date.';
      case 'contact_frequency': return proposal.days && proposal.days >= 1 && proposal.days <= 3660 ? '' : 'Enter 1 to 3660 days.';
      default: return '';
    }
  }

  function replaces(item: NoteCaptureItem, proposal: NoteCaptureProposal): string {
    const current = item.current_value;
    const next = proposal.kind === 'date' ? dateString(proposal) : proposal.kind === 'contact_frequency' ? String(proposal.days) : proposal.value;
    // A proposed date without a year is compared without one, as the store does.
    const held = proposal.kind === 'date' && !proposal.year ? current?.replace(/^\d{4}/, '-') : current;
    if (!current || held === next) return '';
    if (proposal.kind === 'contact_frequency') return `Replaces "${valueText({ ...proposal, days: Number(current) })}"`;
    // Two saved birthdays arrive joined.
    if (proposal.kind === 'date') return `Replaces "${current.split(', ').map((date) => monthDayText(date) || readablePartialDate(date)).join(', ')}"`;
    const definition = definitionFor(proposal.slug);
    return definition.is_sensitive ? 'Replaces a hidden value' : `Replaces "${displayAttributeValue(controlDefinition(definition), { type: 'text', text: current })}"`;
  }

  function outcome(item: NoteCaptureItem): string {
    if (item.decision === 'rejected') return 'Dismissed';
    switch (item.outcome) {
      case 'saved': return 'Saved';
      case 'already_present': return 'Already on the profile';
      case 'changed_since_capture': return 'Changed since the note was read. Not saved.';
      default: return 'No longer fits this field. Not saved.';
    }
  }

  /** Save is in the footer and the notice ends the scroll pane, so a long review would hide why it failed. */
  const reveal = (node: HTMLElement) => node.scrollIntoView?.({ block: 'nearest' });

  onMount(() => void (reading.has(key) ? read() : check()));
</script>

{#snippet readAgain()}<Button label="Read again" onclick={() => void read()} />{/snippet}

{#snippet row(item: NoteCaptureItem)}
  {@const edit = edits[item.id]!}
  {@const proposal = edit.proposal}
  {@const name = fieldName(item.proposal)}
  {@const error = rowError(proposal)}
  {@const previous = replaces(item, proposal)}
  {@const quoteID = `${id}-quote-${item.id}`}
  {@const errorID = `${id}-error-${item.id}`}
  {@const described = error ? `${errorID} ${quoteID}` : quoteID}
  <div class="row">
    <div class="field">
      <Checkbox label={name} bind:checked={edit.ticked} ariaDescribedby={described}
        disabled={saving || (proposal.kind === 'mention' && edit.personID === undefined)} />
    </div>
    <div class="proposal">
      {#if proposal.kind === 'attribute'}
        {@const definition = definitionFor(proposal.slug)}
        {#if editorKind(definition) === 'date'}
          <div role="group" aria-label={name} aria-describedby={described}>
            <DatePicker ariaLabel={name} value={proposal.value ?? null} disabled={saving} onchange={(value) => proposal.value = value} />
          </div>
        {:else}
          <AttributeValueInput definition={controlDefinition(definition)} ariaLabel={name} ariaDescribedby={described} disabled={saving}
            bind:value={() => proposal.value ?? '', (value) => proposal.value = value} />
        {/if}
      {:else if proposal.kind === 'date'}
        <div class="date">
          <AttributeValueInput definition={MONTH} ariaLabel={`${name} month`} ariaDescribedby={described} disabled={saving}
            bind:value={() => String(proposal.month), (value) => proposal.month = Number(value)} />
          <NumberInput ariaLabel={`${name} day`} ariaDescribedby={described} placeholder="Day" min={0} size="lg" block disabled={saving}
            value={proposal.day ?? null} oninput={(value) => proposal.day = value ?? undefined} />
          <NumberInput ariaLabel={`${name} year`} ariaDescribedby={described} placeholder="Year" min={0} size="lg" block disabled={saving}
            value={proposal.year ?? null} oninput={(value) => proposal.year = value ?? undefined} />
        </div>
        <TextInput ariaLabel={`${name} label`} ariaDescribedby={described} placeholder="Label" size="lg" block disabled={saving}
          bind:value={() => proposal.date_label ?? '', (value) => proposal.date_label = value} />
      {:else if proposal.kind === 'category'}
        <TextInput ariaLabel={name} ariaDescribedby={described} size="lg" block disabled={saving}
          bind:value={() => proposal.value ?? '', (value) => proposal.value = value} />
      {:else if proposal.kind === 'reminder'}
        <TextInput ariaLabel="Reminder title" ariaDescribedby={described} size="lg" block disabled={saving}
          bind:value={() => proposal.title ?? '', (value) => proposal.title = value} />
        <div role="group" aria-label="Reminder due date" aria-describedby={described}>
          <DatePicker ariaLabel="Reminder due date" value={proposal.due_date ?? null} disabled={saving} onchange={(value) => proposal.due_date = value} />
        </div>
      {:else if proposal.kind === 'contact_frequency'}
        {@const list = listFor(proposal.days)}
        <div class="interval">
          <span>Every</span>
          <NumberInput ariaLabel={name} ariaDescribedby={described} min={0} size="lg" disabled={saving}
            value={proposal.days ?? null} oninput={(value) => proposal.days = value ?? undefined} />
          <span>days</span>
          {#if list}<span class="muted">List {list}</span>{/if}
        </div>
      {:else}
        <PersonPicker {client} value={edit.personID ?? null} excludeIDs={[personID]} title={`Who is ${name}?`} ariaDescribedby={described} disabled={saving}
          onselect={(picked) => { edit.personID = picked; edit.ticked = true; }} />
      {/if}
      {#if error}<p class="error" id={errorID}>{error}</p>{/if}
      {#if previous}<p class="meta">{previous}</p>{/if}
      <p class="meta muted" id={quoteID}>"{proposal.quote}"</p>
    </div>
  </div>
{/snippet}

<Dialog title="Capture details" onclose={onClose} busy={saving} cancellable={editable} footerStart={changed ? readAgain : undefined}
  primaryLabel={editable ? selected ? `Save selected (${selected})` : 'Dismiss all' : done ? 'Done' : undefined}
  primaryDisabled={editable && invalid} onprimary={() => editable ? void save() : onClose()}>
  <div class="review">
    {#if step === 'checking'}
      <p role="status">Checking for saved suggestions…</p>
    {:else if step === 'reading'}
      <div class="reading">
        <Spinner />
        <p role="status">Reading your note{provider ? ` with ${provider}` : ''}…</p>
        <p class="meta muted">This can take a few minutes and counts toward your people budget. You can close this, but keep the page open. Until it's done, msgvault can't save other changes.</p>
      </div>
    {:else if shown?.status === 'running'}
      <p role="status">This note is still being read.</p>
      <div><Button label="Check again" onclick={() => void check(shown?.id)} /></div>
    {:else if shown?.status === 'stale'}
      <p role="status">This note changed after it was read.</p>
      <div>{@render readAgain()}</div>
    {:else if shown?.status === 'failed'}
      <InlineNotice message={PROVIDER_FAILED} actionLabel="Read again" onaction={() => void read()} />
    {:else if shown}
      <p class="meta" role="status">{editable ? 'Ticked details are saved to the profile. The rest are dismissed.'
        : items.length ? `${summary}.` : 'No details found in this note.'}</p>
      {#each SECTIONS as [kind, title] (kind)}
        {@const group = items.filter((item) => item.proposal.kind === kind)}
        {#if group.length}
          <DetailSection {title}>
            {#each group as item (item.id)}
              {#if item.decision === 'pending'}{@render row(item)}
              {:else}<DetailRow label={fieldName(item.proposal)} description={outcome(item)}>
                {people.find((person) => `person:${person.id}` === item.applied_ref)?.display_name ?? valueText(item.proposal)}
              </DetailRow>{/if}
            {/each}
          </DetailSection>
        {/if}
      {/each}
      {#if shown.dropped_count}
        <p class="meta muted">{shown.dropped_count === 1 ? "1 suggestion was left out because it didn't" : `${shown.dropped_count} suggestions were left out because they didn't`} match the note or fit the profile.</p>
      {/if}
    {/if}
    {#if failure}
      <div {@attach reveal}>
        <!-- `actions` keeps the button beside the sentence alone, so steps under it get the full width. -->
        <InlineNotice message={failure.message} details={failure.details || undefined} actions={failure.actions}>
          {#if failure.steps}<p>{failure.steps}</p>{/if}
          {#if failure.sensitiveHint}<p>Notes also need <code>--allow-sensitive</code>. Or add a new provider in Settings with Your notes and Allow sensitive content ticked.</p>{/if}
        </InlineNotice>
      </div>
    {/if}
  </div>
</Dialog>

<style>
  .review { display: flex; min-width: 0; flex-direction: column; gap: var(--space-section); }
  p { margin: 0; }
  .meta { font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .muted { color: var(--text-muted); }
  code { white-space: nowrap; }
  .error { color: var(--text-danger); font-size: var(--type-small-size); line-height: var(--type-small-line); }
  .reading { display: flex; flex-direction: column; align-items: center; gap: var(--space-group); text-align: center; }
  .row { display: flex; align-items: flex-start; gap: var(--space-group); padding: var(--row-pad-y) var(--row-pad-x); box-shadow: inset 0 -1px 0 var(--border-muted); }
  .field { width: var(--detail-label-width); flex: none; }
  .proposal { display: flex; min-width: 0; flex: 1; flex-direction: column; gap: var(--space-tight); }
  .date { display: grid; grid-template-columns: minmax(0, 2fr) minmax(0, 1fr) minmax(0, 1fr); gap: var(--space-group); }
  .date :global(.kit-text-input) { width: 100%; min-width: 0; }
  .interval { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-group); }
  .interval :global(.kit-number-input) { width: 96px; }
  @media (max-width: 640px) {
    .row { flex-direction: column; align-items: stretch; }
    .field { width: auto; }
  }
</style>
