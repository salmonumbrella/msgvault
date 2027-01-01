<script lang="ts">
  import { Button, Chip, CopyValue, IconButton, Menu, MenuContent, MenuItem, MenuSeparator, MenuTrigger, copyToClipboard } from '@kenn-io/kit-ui';
  import Eye from '@lucide/svelte/icons/eye';
  import EyeOff from '@lucide/svelte/icons/eye-off';
  import Plus from '@lucide/svelte/icons/plus';
  import X from '@lucide/svelte/icons/x';

  import type {
    AttributeDefinition,
    PersonAttributeValue,
    PersonContactPoint,
  } from '../../api/generated/models';
  import type { DirectoryProfileConflict, PersonProfilePatchRequest } from '../../directory/models';
  import type { DirectoryProfileController } from '../../directory/profile-controller.svelte';
  import { CONTACT_LABELS, DATE_LABELS } from '../../directory/contact-labels';
  import { readablePartialDate } from '../../directory/dates';
  import { daysUntilNext, labelPatch, primaryPatch, typeLabel } from '../../people/person-field-groups';
  import { postalAddressText } from '../../directory/postal-address';
  import AttributeEditor from '../directory/AttributeEditor.svelte';
  import { displayAttributeValue, joinDefinitions, isAttributeRevealed, supportedAttribute, canAddAttribute, canEditAttribute, canCloseAttribute, type JoinedAttribute } from '../directory/attribute-value';
  import DetailRow from './DetailRow.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import StructuredProfileEditor, { type StructuredProfileRecord as FieldRecord, type StructuredProfileSectionName as FieldSection } from '../directory/StructuredProfileEditor.svelte';

  interface Props {
    controller: DirectoryProfileController;
    /** Shown beside the contact frequency when the person is overdue. */
    overdue?: boolean;
    /** Rows shown after the values, before the add line. */
    summary?: import('svelte').Snippet;
    /** A conflict the person header already shows. */
    reported?: DirectoryProfileConflict;
    onAnnounce?: (message: string) => void;
  }

  let { controller, overdue = false, summary = undefined, reported = undefined, onAnnounce }: Props = $props();

  /** The group the open editor sits in, under one of its rows or at its end. Without one it follows the add line. */
  type Place = { key: string; heading: string; after?: string };
  type Editing = { place?: Place } & (
    | { kind: 'profile'; section: FieldSection; current?: FieldRecord; contactKind?: string; nameKind?: string }
    | { kind: 'attribute'; universalID: string; current?: PersonAttributeValue });
  type ProfileAdd = { label: string; section: FieldSection; contactKind?: string; nameKind?: string };

  // `key` and `group` are the group a row sits in and its heading; `label` names the row itself.
  type Row = { id: string; key: string; group: string; label: string; value: string } & (
    | { kind: 'profile'; section: FieldSection; record: FieldRecord; soon?: string }
    | { kind: 'attribute'; definition: AttributeDefinition; current: PersonAttributeValue });

  let confirming = $state<string>();
  let editing = $state<Editing>();
  let revealed = $state<Record<string, boolean>>({});

  const profile = $derived(controller.structuredProfile);
  const fields = $derived(joinDefinitions(controller.definitions, controller.attributes?.attributes ?? []));
  const activeEditor = $derived.by(() => { const target = editing; return target?.kind === 'attribute' ? fields.find((field) => field.definition.universal_id === target.universalID) : undefined; });
  $effect(() => {
    if (editing?.kind !== 'attribute') return;
    if (!activeEditor || !activeEditor.definition.is_active || !activeEditor.definition.ui_editable || !activeEditor.definition.api_mutable || !supportedAttribute(activeEditor.definition) || !isAttributeRevealed(activeEditor.definition, revealed)) close();
  });

  const NAME_LABELS: Record<string, string> = { nickname: 'Nickname', phonetic: 'Pronunciation', sort: 'Sorted as' };

  function nameText(name: NonNullable<typeof profile>['names'][number]): string {
    return name.formatted ?? ([name.given_name, name.family_name].filter(Boolean).join(' ') || name.original_value);
  }

  // Like a phone's contact card: each group's label once above its values.
  const rows = $derived.by(() => {
    const result = new Map<string, Row[]>();
    const push = (row: Row) => result.set(row.key, [...(result.get(row.key) ?? []), row]);
    const add = (section: FieldSection, record: FieldRecord, group: string, value: string, label = group, soon?: string) =>
      push({ id: `${section}:${record.envelope.id}`, key: `${section}:${group}`, kind: 'profile', section, record, group, label, value, soon });
    const kinds = Object.keys(CONTACT_LABELS);
    const points = [...(profile?.contact_points ?? [])].sort((a, b) => kinds.indexOf(a.address_kind) - kinds.indexOf(b.address_kind));
    const addPoint = (point: PersonContactPoint) => add('contact_points', point, CONTACT_LABELS[point.address_kind] ?? 'Contact', point.original_value);
    for (const address of profile?.addresses ?? []) add('addresses', address, 'Location', postalAddressText(address), 'Address');
    points.filter((point) => point.address_kind === 'email' || point.address_kind === 'phone').forEach(addPoint);
    for (const date of profile?.dates ?? []) {
      const days = date.date_kind === 'death' ? null : daysUntilNext(date.date, new Date());
      add('dates', date, 'Dates', readablePartialDate(date.date) || (date.date_text ?? date.original_value),
        date.label ?? DATE_LABELS[date.date_kind] ?? 'Date', days === null || days > 30 ? undefined : days ? `in ${days}d` : 'Today');
    }
    points.filter((point) => point.address_kind !== 'email' && point.address_kind !== 'phone').forEach(addPoint);
    for (const name of profile?.names ?? []) add('names', name, NAME_LABELS[name.name_kind] ?? 'Name', nameText(name));
    for (const category of profile?.categories ?? []) add('categories', category, 'Category', category.original_value);
    for (const media of profile?.media ?? []) add('media', media, media.media_kind.charAt(0).toUpperCase() + media.media_kind.slice(1), media.original_value || media.uri || 'Inline media');
    for (const { definition, current } of fields) {
      const { universal_id: key, label } = definition;
      for (const value of current) {
        push({ id: `attribute:${key}:${value.id}`, key, kind: 'attribute', group: label, label, value: displayAttributeValue(definition, value.value), definition, current: value });
      }
    }
    return result;
  });

  const addableAttributes = $derived(fields.filter((field) => field.definition.is_active && field.definition.api_mutable && field.definition.ui_creatable && supportedAttribute(field.definition) && (field.definition.cardinality === 'multi' || field.current.length === 0)));

  // `items` are the group's rows, with a gap where the open editor goes. The editor is one more keyed item, so
  // a reload that replaces or removes its row moves it instead of remounting it and losing the draft.
  const grouped = $derived.by(() => {
    const result = new Map(rows);
    const place = editing?.place;
    if (place && !result.has(place.key)) result.set(place.key, []);
    return [...result].map(([key, members]) => {
      const first = members[0];
      // A text field's several values are chips, which a form follows rather than splits.
      const chips = first?.kind === 'attribute' && first.definition.value_type === 'text' && first.definition.cardinality === 'multi' && !first.definition.is_sensitive;
      const items: Array<Row | undefined> = [...members];
      if (place?.key === key) {
        const at = chips ? -1 : members.findIndex((row) => row.id === place.after);
        items.splice(at < 0 ? members.length : at + 1, 0, undefined);
      }
      return { key, members, items, chips, heading: first?.group ?? place!.heading, add: first && groupAdd(first) };
    });
  });

  // A kind with a group is added from the group's heading, so neither list below repeats it.
  const offered = $derived(new Set(grouped.map((group) => group.add?.opens)));
  const ungrouped = (item: ProfileAdd) => !offered.has(editorKey({ kind: 'profile', ...item }));

  // The common kinds with no value yet, each with its own add link. Dates can hold others and no birthday.
  const common = $derived([
    ...[
      { label: 'Phone', section: 'contact_points', contactKind: 'phone' } as const,
      { label: 'Email', section: 'contact_points', contactKind: 'email' } as const,
      { label: 'Address', section: 'addresses' } as const,
    ].filter(ungrouped),
    ...(profile?.dates.some((date) => date.date_kind === 'birthday') ? [] : [{ label: 'Birthday', section: 'dates' } as const]),
  ]);

  const moreProfile = $derived.by(() => {
    const items: ProfileAdd[] = [
      { label: 'Nickname', section: 'names', nameKind: 'nickname' },
      { label: 'Pronunciation', section: 'names', nameKind: 'phonetic' },
      { label: 'Website', section: 'contact_points', contactKind: 'url' },
      { label: 'Messaging address', section: 'contact_points', contactKind: 'impp' },
      { label: 'Social profile', section: 'contact_points', contactKind: 'social' },
      { label: 'Language', section: 'contact_points', contactKind: 'language' },
      { label: 'Calendar', section: 'contact_points', contactKind: 'calendar' },
      { label: 'Date', section: 'dates' },
      { label: 'Another name', section: 'names' },
      { label: 'Category', section: 'categories' },
      { label: 'Media metadata', section: 'media' },
    ];
    // A person has one pronunciation, so its group offers no second one either.
    const pronounced = profile?.names.some((name) => name.name_kind === 'phonetic');
    return items.filter((item) => ungrouped(item) && !(pronounced && item.nameKind === 'phonetic'));
  });
  const moreAttributes = $derived(addableAttributes.filter((field) => field.current.length === 0));

  function open(target: Editing): void {
    confirming = undefined;
    editing = target;
  }

  // Choosing a hidden field reveals it, then opens its form.
  function addAttribute(field: JoinedAttribute, place?: Place): void {
    const definition = field.definition;
    if (!isAttributeRevealed(definition, revealed)) toggleReveal(definition);
    if (canAddAttribute(field, controller, revealed)) open({ kind: 'attribute', universalID: definition.universal_id, place });
  }

  function addBlocked(field: JoinedAttribute): boolean {
    return !controller.attributes || !!controller.attributesError || (isAttributeRevealed(field.definition, revealed) && !canAddAttribute(field, controller, revealed));
  }

  /** The add control on a group's heading line, where the group takes another value. */
  function groupAdd(row: Row): { name: string; opens?: string; disabled: boolean; run: () => void } | undefined {
    const place = { key: row.key, heading: row.group };
    if (row.kind === 'attribute') {
      const field = addableAttributes.find((field) => field.definition.universal_id === row.key);
      return field && { name: row.group, disabled: addBlocked(field), run: () => addAttribute(field, place) };
    }
    const name = row.section === 'names' ? (row.record as { name_kind: string }).name_kind : undefined;
    if (name === 'phonetic') return;
    const contactKind = row.section === 'contact_points' ? (row.record as PersonContactPoint).address_kind : undefined;
    const target: Editing = { kind: 'profile', section: row.section, contactKind, nameKind: name && NAME_LABELS[name] ? name : undefined, place };
    const noun = row.section === 'addresses' ? 'address' : row.section === 'dates' ? 'date' : row.group.toLowerCase();
    return { name: noun, opens: editorKey(target), disabled: !controller.canWriteProfile, run: () => open(target) };
  }

  // A label or primary change is one write, made like a removal: any open form closes first.
  function write(patch: PersonProfilePatchRequest): void {
    confirming = undefined;
    close();
    void controller.patchProfile(patch);
  }

  async function copy(text: string): Promise<void> {
    // Copy first: an optional call would skip its argument when nothing listens.
    const copied = await copyToClipboard(text);
    onAnnounce?.(copied ? 'Copied' : "Couldn't copy.");
  }

  function startRemove(row: Row): void {
    close();
    confirming = row.id;
  }

  function rowMenu(row: Row) {
    const items: Array<{ label: string; onselect: () => void; danger?: boolean; disabled?: boolean }> = [];
    if (!sensitive(row)) items.push({ label: 'Copy', onselect: () => void copy(row.value) });
    if (row.kind === 'profile' && (row.section === 'contact_points' || row.section === 'addresses')) {
      const section = row.section;
      const record = row.record as PersonContactPoint;
      const sameKind = ((profile?.[section] ?? []) as PersonContactPoint[]).filter((other) => other.address_kind === record.address_kind);
      if (sameKind[0]?.envelope.id !== record.envelope.id) {
        items.push({ label: 'Make primary', disabled: !controller.canWriteProfile, onselect: () => write(primaryPatch(section, record, sameKind)) });
      }
    }
    items.push({ label: 'Remove', danger: true, disabled: !canRemove(row) || sensitive(row), onselect: () => startRemove(row) });
    return items;
  }

  function valueLabelOf(row: Row): string {
    const scope = scopeOf(row);
    return `${row.label}: ${sensitive(row) && row.kind === 'attribute' ? `value ${row.current.ordinal + 1}` : row.value}${scope ? ` · ${scope}` : ''}`;
  }

  function scopeOf(row: Row): string {
    if (row.kind !== 'profile' || row.section !== 'contact_points') return '';
    const point = row.record as PersonContactPoint;
    return [point.service_slug, point.scope_kind, point.scope_value].filter(Boolean).join(' · ');
  }

  function editorKey(target: Editing): string {
    if (target.kind === 'profile') return `${target.section}:${target.current?.envelope.id ?? 'new'}:${target.contactKind ?? ''}:${target.nameKind ?? ''}`;
    return `${target.universalID}:${target.current?.id ?? 'new'}`;
  }

  function startEdit(row: Row): void {
    const place = { key: row.key, heading: row.group, after: row.id };
    open(row.kind === 'profile'
      ? { kind: 'profile', section: row.section, current: row.record, place }
      : { kind: 'attribute', universalID: row.key, current: row.current, place });
  }

  function close(): void {
    if (editing?.kind === 'profile' && controller.draft?.kind === 'profile' && !controller.discardProfileDraft()) return;
    else if (editing?.kind === 'attribute') controller.discardAttributeDraft(activeEditor?.definition.slug ?? '');
    editing = undefined;
  }

  function sensitive(row: Row): boolean {
    return row.kind === 'attribute' && row.definition.is_sensitive && !isAttributeRevealed(row.definition, revealed);
  }

  // The Remove button is disabled whenever the row can't be removed.
  async function remove(row: Row): Promise<void> {
    if (row.kind === 'profile') await controller.patchProfile({ [row.section]: { supersede: [row.record.envelope.id] } } as PersonProfilePatchRequest);
    else await controller.clearAttribute(row.definition.slug, row.current.id, row.definition.cardinality === 'multi' ? row.current.ordinal : undefined);
    if (controller.draft === null && controller.conflict === null) confirming = undefined;
  }

  async function reload(): Promise<void> {
    const result = await controller.reload();
    if (result.ok && controller.draft === null) confirming = undefined;
  }

  function canEdit(row: Row): boolean {
    if (row.kind === 'profile') return controller.canWriteProfile && !(row.section === 'media' && 'has_data' in row.record && row.record.has_data);
    return canEditAttribute(row.definition, controller);
  }

  function canRemove(row: Row): boolean {
    return row.kind === 'profile' ? controller.canWriteProfile : canCloseAttribute(row.definition, controller);
  }

  function toggleReveal(definition: AttributeDefinition): void {
    const shown = !revealed[definition.universal_id];
    revealed = { ...revealed, [definition.universal_id]: shown };
    if (!shown) {
      controller.discardAttributeDraft(definition.slug);
      if (editing?.kind === 'attribute' && editing.universalID === definition.universal_id) close();
      if (confirming?.startsWith(`attribute:${definition.universal_id}:`)) confirming = undefined;
    }
  }
</script>

<div class="fields">
  {#if !controller.structuredProfileETag}<InlineNotice tone="warning" message="Couldn't load this person's latest version." actionLabel={controller.canReload ? 'Reload' : undefined} onaction={() => void controller.reload()} />{/if}
  {#if controller.definitionsError}<InlineNotice message="Couldn't load fields." details={controller.definitionsError} actionLabel="Retry" onaction={() => void controller.reloadDefinitions()} />{/if}
  {#if !controller.attributes || controller.attributesError}<InlineNotice message="Couldn't load field values." details={controller.attributesError ?? undefined} actionLabel={controller.canReload ? 'Retry' : undefined} onaction={() => void controller.reload()} />{/if}
  {#snippet editor()}
    {#key editing && editorKey(editing)}
      {#if editing?.kind === 'profile'}
        <StructuredProfileEditor {controller} section={editing.section} current={editing.current} contactKind={editing.contactKind} nameKind={editing.nameKind} onDone={close} onCancel={close} />
      {:else if editing?.kind === 'attribute' && activeEditor}
        <AttributeEditor {controller} definition={activeEditor.definition} current={editing.current} sensitiveRevealed onDone={close} onCancel={close} />
        {#if activeEditor.definition.is_sensitive}<Button label={`Hide ${activeEditor.definition.label}`} onclick={() => toggleReveal(activeEditor!.definition)} />{/if}
      {/if}
    {/key}
  {/snippet}
  {#snippet addLink(text: string, disabled: boolean, run: () => void, name?: string)}
    <!-- kit-ui-check-ignore: add links in the field list, styled like a contact card's add rows. -->
    <button type="button" class="add-link" aria-label={name} {disabled} onclick={run}><Plus size={14} aria-hidden="true" />{text}</button>
  {/snippet}
  {#snippet confirmation(row: Row)}
    {@const valueLabel = valueLabelOf(row)}
    <div class="notice" role="group" aria-label={`Confirm removing ${valueLabel}`}>
      <span>Remove {valueLabel} and keep it in History?</span>
      <Button label="Cancel" disabled={controller.mutationPending} onclick={() => confirming = undefined} />
      <Button label="Remove" tone="danger" disabled={!canRemove(row) || sensitive(row)} onclick={() => void remove(row)} />
    </div>
  {/snippet}
  {#each grouped as { key, heading, members, items, chips, add } (key)}
    <div class="group">
      <div class="heading">
        <h3>{heading}</h3>
        {#if add}{@render addLink('Add', add.disabled, add.run, `Add ${add.name}`)}{/if}
      </div>
      <div class={chips ? 'chips' : 'rows'}>
        {#each items as row (row?.id ?? 'editor')}
          {#if !row}
            {@render editor()}
          {:else}
            {@const valueLabel = valueLabelOf(row)}
            {#if chips}
              <Chip tone="neutral" uppercase={false} class="value-chip">
                {#if canEdit(row)}
                  <!-- kit-ui-check-ignore: the chip's own text opens its editor; a Button would draw a second box inside the chip. -->
                  <button type="button" class="chip-edit kit-control-states" aria-label={`Edit ${valueLabel}`} onclick={() => startEdit(row)}>{row.value}</button>
                {:else}{row.value}{/if}
                {#snippet trailing()}
                  <IconButton size="sm" ariaLabel={`Remove ${valueLabel}`} disabled={!canRemove(row)} onclick={() => startRemove(row)}><X size={12} aria-hidden="true" /></IconButton>
                {/snippet}
              </Chip>
            {:else}
              {@const record = row.kind === 'profile' ? row.record as PersonContactPoint : undefined}
              {@const copyable = record?.address_kind === 'email' || record?.address_kind === 'phone'}
              {@const scope = scopeOf(row)}
              <!-- The row is the edit control; a separate pencil would be a second path to the same editor. -->
              <!-- Clicking a copyable value copies it, so its row says Edit; that cue sits in the value, which passes clicks to the row. -->
              <DetailRow actionLabel={`Edit ${valueLabel}`} menuLabel={valueLabel} menu={rowMenu(row)} description={row.kind === 'profile' && row.section === 'dates' ? row.label : undefined}
                onclick={canEdit(row) && !sensitive(row) ? () => startEdit(row) : undefined}>
                <span class="line">
                  {#if sensitive(row)}<span class="hidden-value">Hidden</span>{:else if copyable}<span class="contact-value"><CopyValue value={row.value} label={row.label} ariaLabel={`Copy ${row.value}`} wrap /></span>{:else}<span>{row.value}</span>{/if}
                  {#if row.kind === 'profile' && row.soon}<Chip size="xs" tone="info" uppercase={false}>{row.soon}</Chip>{/if}
                  {#if row.kind === 'profile' && record && (copyable || record.address_kind === 'postal')}
                    {@const section = row.section as 'contact_points' | 'addresses'}
                    {@const current = typeLabel(record.envelope)}
                    <span class="extras">
                      <Menu>
                        <MenuTrigger class="label-trigger" ariaLabel={`Label for ${valueLabel}${current ? `: ${current}` : ''}`} disabled={!controller.canWriteProfile}>
                          <Chip size="xs" tone={current ? 'neutral' : 'muted'} uppercase={false}>{current ?? '+ label'}</Chip>
                        </MenuTrigger>
                        <MenuContent ariaLabel={`Label for ${valueLabel}`}>
                          {#each ['Work', 'Home', 'Other', ...(record.address_kind === 'phone' ? ['Mobile'] : [])] as label (label)}
                            <MenuItem onselect={() => write(labelPatch(section, record, label.toLowerCase()))}>{label}</MenuItem>
                          {/each}
                        </MenuContent>
                      </Menu>
                      {#if copyable && canEdit(row)}<span class="edit-hint" aria-hidden="true">Edit</span>{/if}
                    </span>
                  {/if}
                  {#if scope}<small>{scope}</small>{/if}
                  {#if overdue && row.kind === 'attribute' && row.definition.slug === 'contact_frequency'}<span class="overdue">Overdue</span>{/if}
                </span>
                {#snippet actions()}
                  {#if row.kind === 'attribute' && row.definition.is_sensitive}
                    {@const shown = isAttributeRevealed(row.definition, revealed)}
                    <IconButton size="sm" ariaLabel={`${shown ? 'Hide' : 'Show'} ${valueLabel}`} onclick={() => toggleReveal(row.definition)}>
                      {#if shown}<EyeOff size={14} aria-hidden="true" />{:else}<Eye size={14} aria-hidden="true" />{/if}
                    </IconButton>
                  {/if}
                {/snippet}
              </DetailRow>
            {/if}
            {#if !chips && confirming === row.id}{@render confirmation(row)}{/if}
          {/if}
        {/each}
        {#if chips}{#each members.filter((row) => row.id === confirming) as row (row.id)}{@render confirmation(row)}{/each}{/if}
      </div>
    </div>
  {/each}

  {@render summary?.()}

  <div class="add">
    {#each common as kind (kind.label)}
      {@render addLink(`Add ${kind.label.toLowerCase()}`, !controller.canWriteProfile, () => open({ kind: 'profile', ...kind }))}
    {/each}
    <Menu onopenchange={(opened) => { if (opened) void controller.reloadDefinitions(); }}>
      <MenuTrigger class="add-trigger" ariaLabel="More fields">
        <Plus size={14} aria-hidden="true" /> More fields
      </MenuTrigger>
      <MenuContent ariaLabel="More fields">
        {#if moreAttributes.length > 0}
          {#each moreAttributes as field (field.definition.universal_id)}
            <MenuItem textValue={field.definition.label} disabled={addBlocked(field)} onselect={() => addAttribute(field)}>{field.definition.label}</MenuItem>
          {/each}
          <MenuSeparator />
        {/if}
        {#each moreProfile as item (item.label)}
          <MenuItem textValue={item.label} disabled={!controller.canWriteProfile} onselect={() => open({ kind: 'profile', ...item })}>{item.label}</MenuItem>
        {/each}
      </MenuContent>
    </Menu>
  </div>
  {#if editing && !editing.place}{@render editor()}{/if}

  {#if controller.conflict && controller.conflict !== reported && !editing}
    {@const changed = controller.conflict.code === 'person_revision_conflict'}
    <InlineNotice tone={changed ? 'warning' : 'error'} message={changed ? 'This person changed since you opened it.' : "Couldn't save this person."}
      details={changed ? undefined : controller.conflict.message} actionLabel={controller.canReload ? 'Reload' : undefined} onaction={() => void reload()} />
  {/if}
</div>

<style>
  /* Groups of values, each under its label, with a rule between groups. Rows take their inset from the box
   * around the list, and the headings and add links follow it. */
  .fields {
    display: flex;
    min-width: 0;
    flex-direction: column;
  }

  .group {
    display: flex;
    flex-direction: column;
    padding-block: var(--space-box);
  }

  .group:first-child {
    padding-top: 0;
  }

  .group + .group,
  .fields > :global(.detail-row),
  .group ~ .add {
    border-top: 1px solid var(--border-muted);
  }

  /* The label, and at the right end of its line the group's add link. */
  .heading {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-group);
    padding-inline: var(--row-pad-x);
  }

  /* A 24 target that leaves the heading one Meta line high. */
  .heading .add-link {
    min-height: 24px;
    margin-block: calc((var(--type-meta-line) - 24px) / 2);
  }

  h3 {
    min-width: 0;
    margin: 0;
    color: var(--text-muted);
    font-size: var(--type-meta-size);
    font-weight: 600;
    line-height: var(--type-meta-line);
  }

  /* The group's rule divides it from the next, so its rows draw none and sit closer together. */
  .fields :global(.detail-row) {
    box-shadow: none;
    padding-block: var(--space-tight);
  }

  /* Rows lay out as the group's own children; chips wrap, with a form or confirmation on a line of its own. */
  .rows {
    display: contents;
  }

  .rows > :global(.detail-row) {
    margin-top: var(--space-tight);
  }

  /* A labelled row after the groups reads like one more of them: its label above. */
  .fields > :global(.detail-row) {
    flex-wrap: wrap;
    row-gap: var(--space-tight);
    padding-block: var(--space-box);
  }

  .fields > :global(.detail-row > .label) {
    width: 100%;
    font-weight: 600;
  }

  /* The value, its label chip and its notes share a line and wrap together. */
  .line {
    display: flex;
    min-height: var(--type-body-line);
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight) var(--space-group);
  }

  .extras {
    display: inline-flex;
    align-items: center;
    gap: var(--space-group);
  }

  /* An inline editor sits 8 below what it opens from, and 8 above what follows. */
  .fields :global(form) {
    margin: var(--space-group) 0;
  }

  /* The quiet menu button has its own inset, so an address sits closer to it and fits a 300 column. */
  .fields :global(.detail-row:has(.contact-value)) {
    gap: var(--space-tight);
  }

  /* A long address wraps inside its copy control at narrow widths, so all of it stays readable. */
  .contact-value {
    position: relative;
    display: inline-flex;
    max-width: 100%;
    min-width: 0;
    margin-left: calc(-1 * (var(--space-2) + 1px));
    pointer-events: auto;
  }

  /* The chip is its own menu button, on a 24 target that leaves the line 20 high. */
  .fields :global(.kit-menu__trigger.label-trigger) {
    min-height: 24px;
    margin-block: calc(-1 * var(--space-1));
    padding: 0;
    border: 0;
    border-radius: 999px;
    background: none;
    box-shadow: none;
  }

  /* A row's menu stays quiet until it is pointed at, focused or open. */
  .fields :global(.detail-row > .actions .kit-menu__trigger:not(:hover, :focus-visible, [aria-expanded="true"])) {
    border-color: transparent;
    background: none;
    box-shadow: none;
  }

  .edit-hint,
  .hidden-value,
  small {
    color: var(--text-muted);
  }

  .edit-hint,
  small {
    font-size: var(--type-meta-size);
    line-height: var(--type-meta-line);
  }

  .overdue {
    margin-left: var(--space-group);
    padding: 0 var(--chip-pad-x);
    border-radius: var(--radius-md);
    background: var(--status-warning-bg);
    color: var(--status-warning-ink);
    font-size: var(--type-small-size);
    line-height: var(--type-small-line);
  }

  .chips {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-group);
    margin-top: var(--space-group);
    padding-inline: var(--row-pad-x);
  }

  .chips > :global(form),
  .chips > .notice {
    flex-basis: 100%;
    margin: 0;
  }

  /* A long value wraps inside its chip (tokens.css), so all of it stays readable. */
  .chips :global(.value-chip) {
    max-width: 100%;
    min-height: var(--control-h);
    border-radius: var(--radius-md);
    font-size: var(--type-meta-size);
    font-weight: 400;
  }

  /* kit-ui-check-ignore: the label holds the edit button, which the cap-height trim on chip text would collapse. */
  .fields .chips :global(.value-chip > .kit-chip__label) {
    margin: 0;
    padding-block: var(--space-tight);
    line-height: var(--type-meta-line);
    text-box: normal;
  }

  /* kit-ui-check-ignore: the chip's text, which opens its editor. */
  .chip-edit {
    padding: 0;
    border: 0;
    background: none;
    color: inherit;
    cursor: pointer;
    font: inherit;
    text-align: left;
    overflow-wrap: anywhere;
  }

  .chip-edit:hover {
    text-decoration: underline;
  }

  /* One add line after the groups: the empty common kinds, then More fields, 12 apart on a 28 line. */
  .add {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    column-gap: var(--space-box);
    padding: var(--space-group) var(--row-pad-x) 0;
  }

  /* kit-ui-check-ignore: add links read as links in the field list, not buttons. */
  .add-link,
  .add :global(.add-trigger) {
    display: flex;
    min-height: var(--control-h);
    align-items: center;
    gap: var(--space-tight);
    padding: 0;
    border: 0;
    background: none;
    box-shadow: none;
    color: var(--link-ink);
    cursor: pointer;
    font: inherit;
    font-size: var(--type-meta-size);
    line-height: var(--type-meta-line);
  }

  .add-link:hover:not(:disabled),
  .add :global(.add-trigger:hover) {
    text-decoration: underline;
  }

  .add-link:disabled {
    color: var(--text-muted);
    cursor: default;
  }

  /* The remove confirmation: a box padded 12 under its row, its sentence (Meta) then the two buttons 8 apart. */
  .notice {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-group);
    margin: var(--space-group) 0;
    padding: var(--space-box);
    border-radius: var(--radius-md);
    background: var(--bg-inset);
    color: var(--text-secondary);
    font-size: var(--type-meta-size);
    line-height: var(--type-meta-line);
  }

  .notice > span {
    min-width: 0;
    flex: 1 1 12rem;
    overflow-wrap: anywhere;
  }

  .fields > :global(.inline-notice) {
    margin: var(--space-pane) 0;
  }

  .fields > :global(.inline-notice:first-child) {
    margin-top: 0;
  }
</style>
