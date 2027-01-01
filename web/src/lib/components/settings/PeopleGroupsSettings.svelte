<script lang="ts">
  import { Button, ConfirmDialog, debounce, dismissFlash, IconButton, InlineRename, isComposingKey, Modal, SegmentedControl, showFlash, TextInput, Typeahead, type TypeaheadOption } from '@kenn-io/kit-ui';
  import ArrowDown from '@lucide/svelte/icons/arrow-down';
  import ArrowUp from '@lucide/svelte/icons/arrow-up';
  import Briefcase from '@lucide/svelte/icons/briefcase';
  import Coffee from '@lucide/svelte/icons/coffee';
  import Gem from '@lucide/svelte/icons/gem';
  import GraduationCap from '@lucide/svelte/icons/graduation-cap';
  import Handshake from '@lucide/svelte/icons/handshake';
  import Heart from '@lucide/svelte/icons/heart';
  import House from '@lucide/svelte/icons/house';
  import Pencil from '@lucide/svelte/icons/pencil';
  import Rocket from '@lucide/svelte/icons/rocket';
  import Star from '@lucide/svelte/icons/star';
  import Trash2 from '@lucide/svelte/icons/trash-2';
  import UserPlus from '@lucide/svelte/icons/user-plus';
  import Users from '@lucide/svelte/icons/users';
  import { getContext, onDestroy, onMount, tick } from 'svelte';

  import type { APIClient } from '../../api/client';
  import { addPersonGroupMembers, createPersonGroup, deletePersonGroup, listDirectoryPeople, listPersonGroups, patchPersonGroup, removePersonGroupMembers, reorderPersonGroups } from '../../api/generated/api/api';
  import type { PersonGroup } from '../../api/generated/models';
  import InlineNotice from '../common/InlineNotice.svelte';

  let { client, onOpenGroup, onGroupDelete }: { client: APIClient; onOpenGroup?: (groupID: number) => void; onGroupDelete?: (groupID: number) => void } = $props();

  // The first is the default, and stands in for an icon saved through the API that this page doesn't know.
  const icons = [
    { value: 'users', label: 'People', icon: Users },
    { value: 'briefcase', label: 'Briefcase', icon: Briefcase },
    { value: 'house', label: 'House', icon: House },
    { value: 'heart', label: 'Heart', icon: Heart },
    { value: 'star', label: 'Star', icon: Star },
    { value: 'graduation-cap', label: 'Graduation cap', icon: GraduationCap },
    { value: 'handshake', label: 'Handshake', icon: Handshake },
    { value: 'rocket', label: 'Rocket', icon: Rocket },
    { value: 'gem', label: 'Gem', icon: Gem },
    { value: 'coffee', label: 'Coffee', icon: Coffee },
  ];
  const optionFor = (value?: string) => icons.find(option => option.value === value) ?? icons[0]!;
  const iconFor = (value: string) => optionFor(value).icon;
  const people = (count: number) => `${count.toLocaleString()} ${count === 1 ? 'person' : 'people'}`;

  let groups = $state<PersonGroup[]>([]);
  let loading = $state(true);
  let failed = $state(false);
  let refused = $state('');
  let moving = $state(false);
  let renaming = $state<number>();
  let editing = $state<{ group?: PersonGroup }>(); // The dialog: a new group, or this group's icon.
  let name = $state('');
  let icon = $state('users');
  let saving = $state(false);
  let saveError = $state('');
  let deleting = $state<PersonGroup>();
  let deletePending = $state(false);
  let deleteError = $state('');
  let found = $state<TypeaheadOption[]>([]);
  let searching = $state(false);
  let searchError = $state('');
  let root = $state<HTMLElement>();
  let listAbort: AbortController | undefined;
  let searchAbort: AbortController | undefined;
  const undoFlashes: number[] = [];

  const button = (label: string) => Array.from(root?.querySelectorAll('button') ?? []).find(node => node.getAttribute('aria-label') === label);
  const focusNewGroup = () => root?.querySelector<HTMLElement>('header button')?.focus();
  const refusals: Record<string, string> = { person_group_name_taken: 'A group with this name exists', person_group_not_found: 'This group no longer exists', person_profile_not_found: 'This person no longer exists' };

  // Every write: clears the last notice, and returns a refusal in plain words, reloading an out-of-date list first.
  async function write<Result extends { error?: { error?: string }; response: Response }>(pending: Promise<Result>, fallback: string, invalid = fallback): Promise<Result | string> {
    refused = '';
    try {
      const result = await pending;
      if (result.response.ok) return result;
      const code = result.error?.error ?? '';
      if (code === 'person_group_not_found' || code === 'invalid_person_group') await load();
      return code === 'invalid_person_group' ? invalid : refusals[code] ?? fallback;
    } catch { return fallback; }
  }

  async function load(): Promise<void> {
    listAbort?.abort();
    const abort = listAbort = new AbortController();
    loading = true;
    failed = false;
    let next: PersonGroup[] | undefined;
    try { next = (await listPersonGroups({ ...client, signal: abort.signal })).data?.groups; }
    catch { /* The notice below covers it. */ }
    if (abort.signal.aborted) return;
    loading = false;
    failed = !next;
    // Rows from before a failed reload are out of date.
    groups = next ?? [];
    // A row that left the list takes its rename field with it, which would keep the other rows held.
    if (!groups.some(group => group.id === renaming)) renaming = undefined;
  }
  const watchGroups = getContext<((reload?: () => void) => void) | undefined>('msgvault:watch-person-groups');
  onMount(() => {
    watchGroups?.(() => void load());
    void load();
  });
  onDestroy(() => {
    watchGroups?.();
    listAbort?.abort();
    searchSoon.cancel();
    searchAbort?.abort();
    undoFlashes.forEach(dismissFlash);
  });

  function edit(group?: PersonGroup): void {
    name = '';
    icon = group?.icon ?? 'users';
    saveError = '';
    editing = { group };
  }

  async function save(): Promise<void> {
    if (!editing || saving || (!editing.group && !name.trim())) return;
    saving = true;
    saveError = '';
    const result = await write(editing.group
      ? patchPersonGroup({ groupId: editing.group.id }, { icon }, client)
      : createPersonGroup({ name: name.trim(), icon }, client), 'Could not save group.');
    if (typeof result === 'string') saveError = result;
    else { editing = undefined; await load(); }
    saving = false;
  }

  async function rename(group: PersonGroup, next: string): Promise<string | void> {
    const result = await write(patchPersonGroup({ groupId: group.id }, { name: next }, client), 'Could not rename group.', 'A group needs a name');
    if (typeof result !== 'string') return load();
    // A group deleted elsewhere takes its field with it, so the page says why.
    if (!groups.some(other => other.id === group.id)) refused = result;
    return result;
  }

  async function move(index: number, step: -1 | 1): Promise<void> {
    const group = groups[index]!;
    const ids = groups.map(other => other.id);
    ids.splice(index, 1);
    ids.splice(index + step, 0, group.id);
    const pressed = document.activeElement;
    moving = true;
    const result = await write(reorderPersonGroups({ group_ids: ids }, client), 'Could not move group.', 'The groups changed elsewhere. Try again.');
    if (typeof result === 'string') refused = result;
    else await load();
    moving = false;
    await tick();
    // The moved row drops focus, and at either end the pressed button is now disabled.
    if (document.activeElement !== document.body && document.activeElement !== pressed) return;
    const [same, other] = step < 0 ? ['up', 'down'] : ['down', 'up'];
    const target = button(`Move ${group.name} ${same}`);
    (target?.disabled ? button(`Move ${group.name} ${other}`) : target)?.focus();
  }

  async function search(query: string): Promise<void> {
    searchAbort?.abort();
    const abort = searchAbort = new AbortController();
    searching = true;
    searchError = '';
    found = [];
    const q = query.trim();
    let next: TypeaheadOption[] | undefined;
    try {
      const response = await listDirectoryPeople({ ...(q ? { q } : {}), limit: 20 }, { ...client, signal: abort.signal });
      next = response.data && (response.data.people ?? []).map(person => ({ name: String(person.id), label: person.display_name || `Person ${person.id}`, meta: person.organizations.join(', ') }));
    } catch { /* The picker says so below. */ }
    if (abort.signal.aborted) return;
    searching = false;
    found = next ?? [];
    if (!next) searchError = "Couldn't search people.";
  }

  const searchSoon = debounce((query: string) => void search(query), 250);
  // Typing waits for a pause; an empty field, as on open, is asked for at once.
  function queryPeople(query: string): void {
    searchSoon.cancel();
    if (!query.trim()) { void search(''); return; }
    searchAbort?.abort();
    found = [];
    searchError = '';
    searching = true;
    searchSoon(query);
  }

  async function add(group: PersonGroup, personID: string): Promise<void> {
    const person = found.find(option => option.name === personID)!.label;
    const result = await write(addPersonGroupMembers({ groupId: group.id }, { person_ids: [Number(personID)] }, client), 'Could not add to the group.');
    // A section left before the answer has nowhere to undo from.
    if (!root?.isConnected) return;
    if (typeof result === 'string') { refused = result; return; }
    const added = result.data!.added_person_ids;
    if (!added.length) showFlash(`${person} is already in ${group.name}`);
    else undoFlashes.push(showFlash(`Added ${person} to ${group.name}`, { durationMs: 10000, action: { label: 'Undo', onclick: () => void undo(group.id, added) } }));
    await load();
  }

  async function undo(groupId: number, personIDs: number[]): Promise<void> {
    const result = await write(removePersonGroupMembers({ groupId }, { person_ids: personIDs }, client), 'Could not undo.');
    if (typeof result === 'string') { refused = result; return; }
    await load();
    await tick();
    // The Undo button left with its message.
    if (document.activeElement === document.body) button(`Add people to ${groups.find(group => group.id === groupId)?.name}`)?.focus();
  }

  async function remove(): Promise<void> {
    const group = deleting!;
    deletePending = true;
    deleteError = '';
    const result = await write(deletePersonGroup({ groupId: group.id }, client), 'Could not delete group.');
    if (typeof result === 'string') deleteError = result;
    else {
      deleting = undefined;
      onGroupDelete?.(group.id);
      await load();
      // The row that held focus is gone.
      await tick();
      if (document.activeElement === document.body) focusNewGroup();
    }
    deletePending = false;
  }
</script>

<section class="block" aria-label="Groups" bind:this={root}>
  <header><h3>Groups</h3><Button label="New group" size="sm" onclick={() => edit()} /></header>
  {#if failed}<InlineNotice message="Couldn't load groups." actionLabel="Retry" onaction={() => { focusNewGroup(); void load(); }} />{/if}
  {#if refused}<InlineNotice message={refused} />{/if}
  {#if groups.length}
    <ul class="list">
      {#each groups as group, index (group.id)}
        {@const Icon = iconFor(group.icon)}
        {@const held = renaming !== undefined}
        <li>
          <IconButton size="sm" ariaLabel={`Change icon for ${group.name}`} disabled={held} onclick={() => edit(group)}><Icon size={14} aria-hidden="true" /></IconButton>
          {#if renaming === group.id}
            <InlineRename class="rename" name={group.name} ariaLabel={`New name for ${group.name}`} onsave={next => rename(group, next)} onclose={() => (renaming = undefined)} returnFocus={() => button(`Rename ${group.name}`)}>
              {#snippet actions({ saving, save, cancel })}
                <Button size="sm" surface="soft" label="Cancel" disabled={saving} onclick={cancel} />
                <Button size="sm" surface="soft" label="Save" disabled={saving} onclick={save} />
              {/snippet}
            </InlineRename>
          {:else}
            <span class="name">{group.name}</span>
            <span class="muted">{people(group.member_count)}</span>
            <span class="actions">
              <Button size="sm" surface="soft" label="Show in People" ariaLabel={`Show ${group.name} in People`} onclick={() => onOpenGroup?.(group.id)} />
              <Typeahead options={found} value="" remote disabled={held} fallbackLabel="Add people" placeholder="Search saved people" emptyLabel={searchError ? '' : 'No matching people'}
                loading={searching} loadingLabel="Searching…" error={searchError} onquery={queryPeople} onselect={personID => void add(group, personID)}>
                {#snippet trigger({ attachment })}
                  <IconButton size="sm" ariaLabel={`Add people to ${group.name}`} {@attach attachment}><UserPlus size={14} aria-hidden="true" /></IconButton>
                {/snippet}
              </Typeahead>
              <IconButton size="sm" ariaLabel={`Move ${group.name} up`} disabled={held || loading || moving || index === 0} onclick={() => void move(index, -1)}><ArrowUp size={14} aria-hidden="true" /></IconButton>
              <IconButton size="sm" ariaLabel={`Move ${group.name} down`} disabled={held || loading || moving || index === groups.length - 1} onclick={() => void move(index, 1)}><ArrowDown size={14} aria-hidden="true" /></IconButton>
              <IconButton size="sm" ariaLabel={`Rename ${group.name}`} disabled={held || loading || moving} onclick={() => (renaming = group.id)}><Pencil size={14} aria-hidden="true" /></IconButton>
              <IconButton size="sm" tone="danger" ariaLabel={`Delete ${group.name}`} disabled={held} onclick={() => { deleteError = ''; deleting = group; }}><Trash2 size={14} aria-hidden="true" /></IconButton>
            </span>
          {/if}
        </li>
      {/each}
    </ul>
  {:else if loading}<p class="muted" role="status">Loading groups…</p>
  {:else if !failed}<p class="muted">No groups yet</p>{/if}

{#if editing}
  <Modal title={editing.group ? `Change icon for ${editing.group.name}` : 'New group'} onclose={() => { if (!saving) editing = undefined; }}>
    <div class="form">
      {#if !editing.group}
        <label>Name<TextInput bind:value={name} ariaLabel="Name" block autofocus onkeydown={event => { if (event.key === 'Enter' && !isComposingKey(event)) void save(); }} /></label>
      {/if}
      <SegmentedControl block ariaLabel="Icon" options={icons.map(({ value, label }) => ({ value, label, title: label }))} value={optionFor(icon).value} busy={saving} onchange={value => (icon = value)}>
        {#snippet segment(option)}
          {@const Icon = iconFor(option.value)}
          <Icon size={16} aria-hidden="true" />
        {/snippet}
      </SegmentedControl>
      {#if saveError}<InlineNotice message={saveError} />{/if}
    </div>
    {#snippet footer()}
      <Button label="Cancel" disabled={saving} onclick={() => (editing = undefined)} />
      <Button label={editing?.group ? 'Save' : 'Create'} tone="info" surface="solid" busy={saving} disabled={!editing?.group && !name.trim()} onclick={() => void save()} />
    {/snippet}
  </Modal>
{/if}
{#if deleting}
  <ConfirmDialog
    open
    title="Delete group"
    message={`People in ${deleting.name} stay in msgvault.`}
    error={deleteError || undefined}
    confirmLabel="Delete group"
    busy={deletePending}
    onconfirm={() => void remove()}
    oncancel={() => (deleting = undefined)}
  />
{/if}
</section>

<style>
  .block,
  .form {
    display: grid;
    gap: var(--field-gap);
    min-width: 0;
  }
  header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--control-gap);
  }
  h3 {
    margin: 0;
    font-size: var(--font-size-md);
    font-weight: var(--font-weight-semibold);
  }
  .list {
    display: grid;
    margin: 0;
    padding: 0;
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-md);
    list-style: none;
  }
  .list li {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--control-gap);
    min-width: 0;
    min-height: var(--control-h-lg);
    padding: var(--space-1) var(--pane-pad-x);
  }
  .list li + li {
    border-top: 1px solid var(--border-muted);
  }
  .name {
    flex: 1;
    min-width: min(12rem, 100%);
    overflow-wrap: anywhere;
    color: var(--text-primary);
    font-size: var(--font-size-sm);
  }
  .actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--control-gap);
    --typeahead-panel-min-width: 18rem;
  }
  /* In the person search the organization gives way, not the name. */
  li :global(.kit-typeahead__option-label) { flex-shrink: 0; max-width: 100%; overflow-wrap: anywhere; white-space: normal; }
  li :global(.kit-typeahead__option-meta) { flex-shrink: 1; min-width: 0; }
  li > :global(.rename) {
    flex: 1;
    min-width: 0;
  }
  /* Lets the field shrink, so Cancel and Save stay inside a narrow row. */
  li :global(.rename .kit-text-input) {
    min-width: 0;
  }
  label {
    display: grid;
    gap: var(--label-gap);
  }
  .muted {
    margin: 0;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }
  /* A wrapped row's buttons sit nearer their own name than the next one. */
  @media (max-width: 640px) {
    .list li { padding-block: var(--pane-pad-x); }
    /* A group has more buttons than fit a phone's width at the usual gap. */
    .actions { gap: var(--space-1); }
  }
</style>
