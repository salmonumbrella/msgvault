<script lang="ts">
  import { appShortcuts, Menu, MenuContent, MenuItem, MenuRadioGroup, MenuRadioItem, MenuSeparator, MenuTrigger, NumberInput } from '@kenn-io/kit-ui';
  import ChevronDown from '@lucide/svelte/icons/chevron-down';
  import type { PersonAttributeGroup } from '../../api/generated/models';
  import { cadenceList } from '../../directory/labels';
  import type { DirectoryProfileOperationBlocked } from '../../directory/models';
  import type { DirectoryProfileController } from '../../directory/profile-controller.svelte';
  import { DUE_WITHIN_MAX } from '../../explore/models';
  import { CONTACT_LISTS } from '../../people/keep-in-touch';
  import Dialog from '../common/Dialog.svelte';
  import { canAddAttribute, canCloseAttribute, canEditAttribute } from '../directory/attribute-value';

  let { profile, group, label, save }: {
    profile: DirectoryProfileController;
    group: PersonAttributeGroup;
    /** The interval and its due date in words. */
    label: string;
    save: (write: () => Promise<void | DirectoryProfileOperationBlocked>) => Promise<boolean>;
  } = $props();

  const id = $props.id();
  const current = $derived(group.current[0]);
  const days = $derived(current?.value.integer);
  const canSet = $derived(current
    ? canEditAttribute(group.definition, profile)
    : canAddAttribute({ definition: group.definition, current: [], history: [] }, profile, {}));

  let open = $state(false);
  let entering = $state(false);
  let entered = $state<number | null>(null);
  const valid = $derived(entered !== null && entered >= 1 && entered <= DUE_WITHIN_MAX);
  $effect(() => {
    if (open) return appShortcuts.pushScope('keep-in-touch-menu');
  });

  function set(next: number): void {
    if (next === days) return;
    void save(() => profile.setAttribute(group.definition.slug, { value: { type: 'integer', integer: next }, expected_value_id: current?.id ?? 0 }));
  }

  function saveEntered(): void {
    if (!valid) return;
    entering = false;
    set(entered!);
  }
</script>

<div class="keep-in-touch" data-keep-in-touch>
  <Menu align="start" bind:open>
    <MenuTrigger title={days ? label : undefined}>
      {days ? cadenceList({ frequency_days: days, list: CONTACT_LISTS.find(item => item.days === days)?.list }) : 'Keep in touch'}
      <ChevronDown size={12} aria-hidden="true" />
    </MenuTrigger>
    <MenuContent ariaLabel="Keep in touch">
      <MenuRadioGroup ariaLabel="Contact list" value={String(days)} onchange={value => set(Number(value))}>
        {#each CONTACT_LISTS as item (item.list)}
          <MenuRadioItem value={String(item.days)} disabled={!canSet} closeOnSelect>List {item.list} · {item.label}</MenuRadioItem>
        {/each}
      </MenuRadioGroup>
      <MenuSeparator />
      <MenuItem disabled={!canSet} onselect={() => { entered = days ?? null; entering = true; }}>Custom…</MenuItem>
      {#if current}
        <MenuItem disabled={!canCloseAttribute(group.definition, profile)} onselect={() => void save(() => profile.clearAttribute(group.definition.slug, current.id))}>Stop</MenuItem>
      {/if}
    </MenuContent>
  </Menu>
</div>
{#if entering}
  <Dialog title="Keep in touch" width="small" primaryLabel="Save" primaryDisabled={!valid} onprimary={saveEntered} onclose={() => entering = false}>
    <label for={id}>Days between contacts</label>
    <!-- Without preventDefault, Enter would also press the button that gets focus back, and reopen the menu. -->
    <NumberInput {id} bind:value={entered} min={1} max={DUE_WITHIN_MAX} block autofocus onkeydown={event => { if (event.key === 'Enter') { event.preventDefault(); saveEntered(); } }} />
  </Dialog>
{/if}

<style>
  /* One width for "Keep in touch", a list and a number of days, in the weight of the buttons beside it. */
  .keep-in-touch :global(.kit-menu__trigger) { min-width: 8.5rem; font-weight: 500; white-space: nowrap; }
  label { display: block; margin-bottom: var(--space-2); }
</style>
