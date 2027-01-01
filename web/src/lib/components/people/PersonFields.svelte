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

  type Editing =
    | { kind: 'profile'; section: FieldSection; current?: FieldRecord; contactKind?: string; nameKind?: string }
    | { kind: 'attribute'; universalID: string; current?: PersonAttributeValue };

  // `group` is the heading a row sits under; `label` names the row itself.
  type Row = { id: string; group: string; label: string; value: string } & (
    | { kind: 'profile'; section: FieldSection; record: FieldRecord; soon?: string }
    | { kind: 'attribute'; definition: AttributeDefinition; current: PersonAttributeValue });

  let confirming = $state<Row>();
  let editing = $state<Editing>();
  let revealed = $state<Record<string, boolean>>({});

  const profile = $derived(controller.structuredProfile);
  const groups = $derived(joinDefinitions(controller.definitions, controller.attributes?.attributes ?? []));
  const activeEditor = $derived.by(() => { const target = editing; return target?.kind === 'attribute' ? groups.find((field) => field.definition.universal_id === target.universalID) : undefined; });
  $effect(() => {
    if (editing?.kind !== 'attribute') return;
    if (!activeEditor || !activeEditor.definition.is_active || !activeEditor.definition.ui_editable || !activeEditor.definition.api_mutable || !supportedAttribute(activeEditor.definition) || !isAttributeRevealed(activeEditor.definition, revealed)) close();
  });

  const NAME_LABELS: Record<string, string> = { nickname: 'Nickname', phonetic: 'Pronunciation', sort: 'Sorted as' };

  function nameText(name: NonNullable<typeof profile>['names'][number]): string {
    return name.formatted ?? ([name.given_name, name.family_name].filter(Boolean).join(' ') || name.original_value);
  }

  // Like a phone's contact card: each group's label once above its values. The common kinds with no value
  // yet gather into one add line after the groups, so values come first.
  const rows = $derived.by((): Row[] => {
    const result: Row[] = [];
    const add = (section: FieldSection, record: FieldRecord, group: string, value: string, label = group, soon?: string) =>
      result.push({ id: `${section}:${record.envelope.id}`, kind: 'profile', section, record, group, label, value, soon });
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
    for (const group of groups) {
      for (const value of group.current ?? []) {
        result.push({
          id: `attribute:${group.definition.universal_id}:${value.id}`,
          kind: 'attribute',
          group: group.definition.label,
          label: group.definition.label,
          value: displayAttributeValue(group.definition, value.value),
          definition: group.definition,
          current: value,
        });
      }
    }
    return result;
  });

  const grouped = $derived.by(() => {
    const result = new Map<string, Row[]>();
    for (const row of rows) {
      const key = row.kind === 'profile' ? `${row.section}:${row.group}` : row.definition.universal_id;
      result.set(key, [...(result.get(key) ?? []), row]);
    }
    return [...result];
  });

  // A common kind with a value moves to More fields, where another one can still be added.
  const common = $derived.by(() => {
    const points = profile?.contact_points ?? [];
    return [
      { label: 'Phone', filled: points.some((point) => point.address_kind === 'phone'), target: { kind: 'profile', section: 'contact_points', contactKind: 'phone' } as Editing },
      { label: 'Email', filled: points.some((point) => point.address_kind === 'email'), target: { kind: 'profile', section: 'contact_points', contactKind: 'email' } as Editing },
      { label: 'Address', filled: (profile?.addresses ?? []).length > 0, target: { kind: 'profile', section: 'addresses' } as Editing },
      { label: 'Birthday', filled: (profile?.dates ?? []).some((date) => date.date_kind === 'birthday'), target: { kind: 'profile', section: 'dates' } as Editing },
    ];
  });

  const addableAttributes = $derived(groups.filter((field) => field.definition.is_active && field.definition.api_mutable && field.definition.ui_creatable && supportedAttribute(field.definition) && (field.definition.cardinality === 'multi' || field.current.length === 0)));

  const hasPronunciation = $derived((profile?.names ?? []).some((name) => name.name_kind === 'phonetic'));

  const moreProfile = $derived.by(() => {
    const items: Array<{ label: string; section: FieldSection; contactKind?: string; nameKind?: string }> = [];
    for (const kind of common) if (kind.filled && kind.label !== 'Birthday' && kind.target.kind === 'profile') items.push({ label: kind.label, section: kind.target.section, contactKind: kind.target.contactKind });
    items.push({ label: 'Nickname', section: 'names', nameKind: 'nickname' });
    if (!hasPronunciation) items.push({ label: 'Pronunciation', section: 'names', nameKind: 'phonetic' });
    items.push(
      { label: 'Website', section: 'contact_points', contactKind: 'url' },
      { label: 'Messaging address', section: 'contact_points', contactKind: 'impp' },
      { label: 'Social profile', section: 'contact_points', contactKind: 'social' },
      { label: 'Language', section: 'contact_points', contactKind: 'language' },
      { label: 'Calendar', section: 'contact_points', contactKind: 'calendar' },
      { label: 'Date', section: 'dates' },
      { label: 'Another name', section: 'names' },
      { label: 'Category', section: 'categories' },
      { label: 'Media metadata', section: 'media' },
    );
    return items;
  });

  function startAdd(target: Editing): void {
    confirming = undefined;
    editing = target;
  }

  // Choosing a hidden field reveals it, then opens its form.
  function addAttribute(field: JoinedAttribute): void {
    const definition = field.definition;
    if (!isAttributeRevealed(definition, revealed)) toggleReveal(definition);
    if (canAddAttribute(field, controller, revealed)) startAdd({ kind: 'attribute', universalID: definition.universal_id });
  }

  function addBlocked(field: JoinedAttribute): boolean {
    return !controller.attributes || !!controller.attributesError || (isAttributeRevealed(field.definition, revealed) && !canAddAttribute(field, controller, revealed));
  }

  /** The one add control under a group, where the group takes another value. */
  function groupAdd(row: Row): { name: string; disabled: boolean; run: () => void } | undefined {
    if (row.kind === 'attribute') {
      const field = addableAttributes.find((field) => field.definition.universal_id === row.definition.universal_id);
      return field && { name: row.group, disabled: addBlocked(field), run: () => addAttribute(field) };
    }
    const name = row.section === 'names' ? (row.record as { name_kind: string }).name_kind : undefined;
    if (name === 'phonetic') return;
    const contactKind = row.section === 'contact_points' ? (row.record as PersonContactPoint).address_kind : undefined;
    const target: Editing = { kind: 'profile', section: row.section, contactKind, nameKind: name && NAME_LABELS[name] ? name : undefined };
    const noun = row.section === 'addresses' ? 'address' : row.section === 'dates' ? 'date' : row.group.toLowerCase();
    return { name: noun, disabled: !controller.canWriteProfile, run: () => startAdd(target) };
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
    confirming = row;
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

  function editorKey(target: Editing | undefined): string {
    if (!target) return '';
    if (target.kind === 'profile') return `${target.section}:${target.current?.envelope.id ?? 'new'}:${target.contactKind ?? ''}:${target.nameKind ?? ''}`;
    return `${target.universalID}:${target.current?.id ?? 'new'}`;
  }

  function startEdit(row: Row): void {
    confirming = undefined;
    editing =
      row.kind === 'profile'
        ? { kind: 'profile', section: row.section, current: row.record }
        : { kind: 'attribute', universalID: row.definition.universal_id, current: row.current };
  }

  function close(): void {
    if (editing?.kind === 'profile' && controller.draft?.kind === 'profile' && !controller.discardProfileDraft()) return;
    else if (editing?.kind === 'attribute') controller.discardAttributeDraft(activeEditor?.definition.slug ?? '');
    editing = undefined;
  }

  function sensitive(row: Row): boolean {
    return row.kind === 'attribute' && row.definition.is_sensitive && !isAttributeRevealed(row.definition, revealed);
  }

  function closePatch(section: FieldSection, id: number): PersonProfilePatchRequest {
    return { [section]: { supersede: [id] } } as PersonProfilePatchRequest;
  }

  async function closeCurrent(): Promise<void> {
    const pending = confirming;
    if (!pending) return;
    if (pending.kind === 'profile') {
      if (!controller.canWriteProfile) return;
      await controller.patchProfile(closePatch(pending.section, pending.record.envelope.id));
    } else {
      const field = groups.find((field) => field.definition.universal_id === pending.definition.universal_id);
      if (!field || !isAttributeRevealed(field.definition, revealed) || !canCloseAttribute(field.definition, controller)) return;
      await controller.clearAttribute(field.definition.slug, pending.current.id, field.definition.cardinality === 'multi' ? pending.current.ordinal : undefined);
    }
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
      if (confirming?.kind === 'attribute' && confirming.definition.universal_id === definition.universal_id) confirming = undefined;
    }
  }
</script>

<div class="fields">
  {#if !controller.structuredProfileETag}<InlineNotice tone="warning" message="Couldn't load this person's latest version." actionLabel={controller.canReload ? 'Reload' : undefined} onaction={() => void controller.reload()} />{/if}
  {#if controller.definitionsError}<InlineNotice message="Couldn't load fields." details={controller.definitionsError} actionLabel="Retry" onaction={() => void controller.reloadDefinitions()} />{/if}
  {#if !controller.attributes || controller.attributesError}<InlineNotice message="Couldn't load field values." details={controller.attributesError ?? undefined} actionLabel={controller.canReload ? 'Retry' : undefined} onaction={() => void controller.reload()} />{/if}
  {#snippet editor()}
    {#key editorKey(editing)}
      {#if editing?.kind === 'profile'}
        <StructuredProfileEditor {controller} section={editing.section} current={editing.current} contactKind={editing.contactKind} nameKind={editing.nameKind} onDone={close} onCancel={close} />
      {:else if editing?.kind === 'attribute' && activeEditor}
        <AttributeEditor {controller} definition={activeEditor!.definition} current={editing.current} sensitiveRevealed onDone={close} onCancel={close} />
        {#if activeEditor.definition.is_sensitive}<Button label={`Hide ${activeEditor.definition.label}`} onclick={() => toggleReveal(activeEditor!.definition)} />{/if}
      {/if}
    {/key}
  {/snippet}
  {#snippet confirmation(row: Row)}
    {@const valueLabel = valueLabelOf(row)}
    <div class="notice" role="group" aria-label={`Confirm removing ${valueLabel}`}>
      <span>Remove {valueLabel} and keep it in History?</span>
      <Button label="Cancel" disabled={controller.mutationPending} onclick={() => confirming = undefined} />
      <Button label="Remove" tone="danger" disabled={!canRemove(row) || sensitive(row)} onclick={() => void closeCurrent()} />
    </div>
  {/snippet}
  {#each grouped as [key, members] (key)}
    {@const first = members[0]!}
    {@const adding = groupAdd(first)}
    <div class="group">
      <h3>{first.group}</h3>
      {#if first.kind === 'attribute' && first.definition.value_type === 'text' && first.definition.cardinality === 'multi' && !first.definition.is_sensitive}
        <div class="chips">
          {#each members as row (row.id)}
            {@const valueLabel = valueLabelOf(row)}
            <Chip tone="neutral" uppercase={false} class="value-chip">
              {#if canEdit(row)}
                <!-- kit-ui-check-ignore: the chip's own text opens its editor; a Button would draw a second box inside the chip. -->
                <button type="button" class="chip-edit kit-control-states" aria-label={`Edit ${valueLabel}`} onclick={() => startEdit(row)}>{row.value}</button>
              {:else}{row.value}{/if}
              {#snippet trailing()}
                <IconButton size="sm" ariaLabel={`Remove ${valueLabel}`} disabled={!canRemove(row)} onclick={() => startRemove(row)}><X size={12} aria-hidden="true" /></IconButton>
              {/snippet}
            </Chip>
          {/each}
        </div>
        {#each members as row (row.id)}{#if confirming?.id === row.id}{@render confirmation(row)}{/if}{/each}
      {:else}
        {#each members as row (row.id)}
          {@const point = row.kind === 'profile' && row.section === 'contact_points' ? row.record as PersonContactPoint : undefined}
          {@const copyable = point?.address_kind === 'email' || point?.address_kind === 'phone'}
          {@const labelled = row.kind === 'profile' && (copyable || (row.section === 'addresses' && (row.record as PersonContactPoint).address_kind === 'postal'))}
          {@const scope = scopeOf(row)}
          {@const valueLabel = valueLabelOf(row)}
          <!-- The row is the edit control; a separate pencil would be a second path to the same editor. -->
          <!-- Clicking a copyable value copies it, so its row says Edit; that cue sits in the value, which passes clicks to the row. -->
          <DetailRow actionLabel={`Edit ${valueLabel}`} menuLabel={valueLabel} menu={rowMenu(row)} description={row.kind === 'profile' && row.section === 'dates' ? row.label : undefined}
            onclick={canEdit(row) && !sensitive(row) ? () => startEdit(row) : undefined}>
            <span class="line">
              {#if sensitive(row)}<span class="hidden-value">Hidden</span>{:else if copyable}<span class="contact-value"><CopyValue value={row.value} label={row.label} ariaLabel={`Copy ${row.value}`} wrap /></span>{:else}<span class="text-value">{row.value}</span>{/if}
              {#if row.kind === 'profile' && row.soon}<Chip size="xs" tone="info" uppercase={false}>{row.soon}</Chip>{/if}
              {#if labelled && row.kind === 'profile'}
                {@const section = row.section as 'contact_points' | 'addresses'}
                {@const record = row.record as PersonContactPoint}
                {@const current = typeLabel(record.envelope)}
                <span class="extras">
                  <Menu>
                    <MenuTrigger class="label-trigger" ariaLabel={`Label for ${valueLabel}${current ? `: ${current}` : ''}`} disabled={!controller.canWriteProfile}>
                      <Chip size="xs" tone={current ? 'neutral' : 'muted'} uppercase={false}>{current ?? '+ label'}</Chip>
                    </MenuTrigger>
                    <MenuContent ariaLabel={`Label for ${valueLabel}`}>
                      {#each ['Work', 'Home', 'Other', ...(point?.address_kind === 'phone' ? ['Mobile'] : [])] as label (label)}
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
                <IconButton
                  size="sm"
                  ariaLabel={isAttributeRevealed(row.definition, revealed) ? `Hide ${valueLabel}` : `Show ${valueLabel}`}
                  onclick={() => toggleReveal(row.definition)}
                >
                  {#if isAttributeRevealed(row.definition, revealed)}<EyeOff size={14} aria-hidden="true" />{:else}<Eye size={14} aria-hidden="true" />{/if}
                </IconButton>
              {/if}
            {/snippet}
          </DetailRow>
          {#if confirming?.id === row.id}{@render confirmation(row)}{/if}
        {/each}
      {/if}
      {#if adding}
        <!-- kit-ui-check-ignore: add links in the field list, styled like a contact card's add rows. -->
        <button type="button" class="add-link group-add" aria-label={`Add ${adding.name}`} disabled={adding.disabled} onclick={adding.run}>
          <Plus size={14} aria-hidden="true" />Add
        </button>
      {/if}
    </div>
  {/each}

  {#if editing}{@render editor()}{/if}
  {@render summary?.()}

  <div class="add">
    {#each common.filter((kind) => !kind.filled) as kind (kind.label)}
      <!-- kit-ui-check-ignore: add links in the field list, styled like a contact card's add rows. -->
      <button type="button" class="add-link" disabled={!controller.canWriteProfile} onclick={() => startAdd(kind.target)}>
        <Plus size={14} aria-hidden="true" />Add {kind.label.toLowerCase()}
      </button>
    {/each}
    <Menu onopenchange={(open) => { if (open) void controller.reloadDefinitions(); }}>
      <MenuTrigger class="add-trigger" ariaLabel="More fields">
        <Plus size={14} aria-hidden="true" /> More fields
      </MenuTrigger>
      <MenuContent ariaLabel="More fields">
        {#if addableAttributes.length > 0}
          {#each addableAttributes as field (field.definition.universal_id)}
            {@const definition = field.definition}
            <MenuItem textValue={definition.label} disabled={addBlocked(field)} onselect={() => addAttribute(field)}>{definition.label}</MenuItem>
          {/each}
          <MenuSeparator />
        {/if}
        {#each moreProfile as item (item.label)}
          <MenuItem
            textValue={item.label}
            disabled={!controller.canWriteProfile}
            onselect={() => startAdd({ kind: 'profile', section: item.section, contactKind: item.contactKind, nameKind: item.nameKind })}
          >
            {item.label}
          </MenuItem>
        {/each}
      </MenuContent>
    </Menu>
  </div>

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
    align-items: stretch;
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

  h3 {
    margin: 0;
    padding-inline: var(--row-pad-x);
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

  .group > :global(.detail-row) {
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

  .text-value {
    min-width: 0;
  }

  /* An inline editor sits 8 below the row it opens from, and 8 above what follows. */
  .fields > :global(form) {
    margin: var(--space-group) 0;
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

  .edit-hint {
    color: var(--text-muted);
    font-size: var(--type-meta-size);
    line-height: var(--type-meta-line);
  }

  .hidden-value {
    color: var(--text-muted);
  }

  small {
    color: var(--text-muted);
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

  .group-add {
    align-self: flex-start;
    margin-top: var(--space-tight);
    padding-inline: var(--row-pad-x);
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
