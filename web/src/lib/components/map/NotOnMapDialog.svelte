<script lang="ts">
  import { Button } from '@kenn-io/kit-ui';
  import type { UnplacedPerson } from '../../api/generated/models';
  import Dialog from '../common/Dialog.svelte';
  import IdentityAvatar from '../common/IdentityAvatar.svelte';

  interface Props {
    people: UnplacedPerson[];
    onSetLocation: (person: UnplacedPerson) => void;
    onClose: () => void;
  }

  let { people, onSetLocation, onClose }: Props = $props();

  const REASONS = {
    no_town: 'This address names no town',
    town_not_found: "Can't match this address to one town",
  } as const;
</script>

<Dialog title="Not on the map" onclose={onClose}>
  <p>People without an address aren't listed.</p>
  <ul>
    {#each people as person (person.id)}
      <li>
        <IdentityAvatar label={person.display_name} seed={`person:${person.id}`} size={32} />
        <div class="text">
          <span class="name">{person.display_name}</span>
          {#if person.address}<span class="detail">{person.address}</span>{/if}
          <span class="detail">{REASONS[person.reason]}</span>
        </div>
        <div class="action">
          <Button label="Set location" ariaLabel={`Set location for ${person.display_name}`} onclick={() => onSetLocation(person)} />
        </div>
      </li>
    {/each}
  </ul>
</Dialog>

<style>
  p {
    margin: 0;
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
  }

  ul {
    margin: var(--space-3) 0 0;
    padding: 0;
    color: var(--text-primary);
    font-size: var(--font-size-sm);
    list-style: none;
  }

  li {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    align-items: center;
    gap: var(--space-box);
    padding: var(--space-3) 0;
  }

  li:last-child {
    padding-bottom: 0;
  }

  .text {
    display: flex;
    min-width: 0;
    flex-direction: column;
    overflow-wrap: anywhere;
  }

  .name {
    font-weight: var(--font-weight-semibold, 600);
  }

  .detail {
    color: var(--text-secondary);
  }

  @media (max-width: 640px) {
    li {
      grid-template-columns: auto minmax(0, 1fr);
      align-items: start;
      row-gap: var(--space-2);
    }

    .action {
      grid-column: 2;
    }
  }
</style>
