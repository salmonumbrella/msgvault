<script lang="ts">
  import { appShortcuts, isComposingKey, Menu, MenuContent, MenuItem, MenuRadioGroup, MenuRadioItem, MenuSeparator, MenuTrigger, NumberInput } from '@kenn-io/kit-ui';
  import ChevronDown from '@lucide/svelte/icons/chevron-down';
  import type { PersonAttributeGroup } from '../../api/generated/models';
  import type { DirectoryProfileOperationBlocked } from '../../directory/models';
  import type { DirectoryProfileController } from '../../directory/profile-controller.svelte';
  import { DUE_WITHIN_MAX } from '../../explore/models';
  import { CONTACT_LISTS } from '../../people/keep-in-touch';
  import Dialog from '../common/Dialog.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import { canAddAttribute, canCloseAttribute, canEditAttribute } from '../directory/attribute-value';

  let { profile, group, label, save }: {
    profile: DirectoryProfileController;
    group: PersonAttributeGroup;
    /** The trigger's text: the interval and its due date, or "Keep in touch". */
    label: string;
    /** While `covered` answers true, the dialog shows the failure and the header doesn't. */
    save: (write: () => Promise<void | DirectoryProfileOperationBlocked>, covered: () => boolean) => Promise<boolean>;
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

  const covered = () => entering;

  async function set(next: number): Promise<boolean> {
    if (next === days) return true;
    return save(() => profile.setAttribute(group.definition.slug, { value: { type: 'integer', integer: next }, expected_value_id: current?.id ?? 0 }), covered);
  }

  async function saveEntered(): Promise<void> {
    if (!valid || profile.mutationPending) return;
    if (await set(entered!)) entering = false;
  }
</script>

<div class="keep-in-touch" data-keep-in-touch>
  <Menu align="start" bind:open>
    <MenuTrigger>
      {label}
      <ChevronDown size={12} aria-hidden="true" />
    </MenuTrigger>
    <MenuContent ariaLabel="Keep in touch">
      <MenuRadioGroup ariaLabel="Contact list" value={String(days)} onchange={value => void set(Number(value))}>
        {#each CONTACT_LISTS as item (item.list)}
          <MenuRadioItem value={String(item.days)} disabled={!canSet} closeOnSelect>{item.label}</MenuRadioItem>
        {/each}
      </MenuRadioGroup>
      <MenuSeparator />
      <MenuItem disabled={!canSet} onselect={() => { entered = days ?? null; entering = true; }}>Custom…</MenuItem>
      {#if current}
        <MenuItem disabled={!canCloseAttribute(group.definition, profile)} onselect={() => void save(() => profile.clearAttribute(group.definition.slug, current.id), covered)}>Stop</MenuItem>
      {/if}
    </MenuContent>
  </Menu>
</div>
{#if entering}
  <Dialog title="Keep in touch" width="small" onclose={() => entering = false}
    primaryLabel={profile.mutationPending ? 'Saving…' : 'Save'} primaryDisabled={!valid || !canSet} busy={profile.mutationPending} onprimary={() => void saveEntered()}>
    <label for={id}>Days between contacts (1 to {DUE_WITHIN_MAX})</label>
    <!-- Without preventDefault, Enter would also press the button that gets focus back, and reopen the menu. -->
    <NumberInput {id} min={0} bind:value={entered} invalid={entered !== null && !valid} block autofocus onkeydown={event => { if (event.key === 'Enter' && !isComposingKey(event)) { event.preventDefault(); void saveEntered(); } }} />
    {#snippet notice()}{#if profile.conflict}<InlineNotice message={profile.hasUnresolvedConflict ? 'This person changed since you opened it.' : "Couldn't save this person."} actionLabel={profile.hasUnresolvedConflict ? 'Reload' : undefined} onaction={() => void profile.reload()} details={profile.conflict.message} />{/if}{/snippet}
  </Dialog>
{/if}

<style>
  /* The weight of the buttons beside it. */
  .keep-in-touch :global(.kit-menu__trigger) { font-weight: 500; }
  label { display: block; margin-bottom: var(--space-2); }
</style>
