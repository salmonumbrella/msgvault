<script lang="ts">
  import { appShortcuts, Button, Menu, MenuContent, MenuItem, MenuSeparator, MenuTrigger } from '@kenn-io/kit-ui';

  import type { PersonGroup } from '../../api/generated/models';
  import { CONTACT_LISTS } from '../../people/keep-in-touch';

  let { groups, groupsFailed, group = undefined, archived, onKeepInTouch, onAddToGroup, onRemoveFromGroup, onArchive }: {
    /** Null until they load, or when they can't. */
    groups: PersonGroup[] | null;
    groupsFailed: boolean;
    /** The group whose members are listed. */
    group?: PersonGroup;
    archived: boolean;
    onKeepInTouch: (days: number | null) => void;
    onAddToGroup: (group: PersonGroup) => void;
    onRemoveFromGroup: (group: PersonGroup) => void;
    onArchive: () => void;
  } = $props();

  let keeping = $state(false);
  let adding = $state(false);
  $effect(() => { if (keeping) return appShortcuts.pushScope('people-keep-in-touch-menu'); });
  $effect(() => { if (adding) return appShortcuts.pushScope('people-add-to-group-menu'); });
</script>

<Menu bind:open={keeping}>
  <MenuTrigger>Keep in touch…</MenuTrigger>
  <MenuContent ariaLabel="Keep in touch">
    {#each CONTACT_LISTS as list (list.list)}
      <MenuItem onselect={() => onKeepInTouch(list.days)}>{list.label}</MenuItem>
    {/each}
    <MenuSeparator />
    <MenuItem onselect={() => onKeepInTouch(null)}>Stop</MenuItem>
  </MenuContent>
</Menu>
<Menu bind:open={adding}>
  <MenuTrigger>Add to group</MenuTrigger>
  <MenuContent ariaLabel="Add to group" class="people-group-menu">
    {#each groups ?? [] as option (option.id)}
      <MenuItem onselect={() => onAddToGroup(option)}>{option.name}</MenuItem>
    {:else}
      <MenuItem disabled onselect={() => {}}>{groupsFailed ? "Couldn't load groups." : groups ? 'Add groups in Settings → People → Groups' : 'Loading groups…'}</MenuItem>
    {/each}
  </MenuContent>
</Menu>
{#if group}<Button class="people-remove-from-group" label={`Remove from ${group.name}`} title={`Remove from ${group.name}`} onclick={() => onRemoveFromGroup(group)} />{/if}
<Button label={archived ? 'Unarchive' : 'Archive'} onclick={onArchive} />

<style>
  /* A long group name wraps in the menu instead of being cut off. */
  :global(.people-group-menu .kit-menu__item) { white-space: normal; overflow-wrap: anywhere; }
  /* In the bar the button stops at the pane's edge, and kit cuts its label with an ellipsis. */
  :global(.kit-button.people-remove-from-group) { max-width: 100%; }
</style>
