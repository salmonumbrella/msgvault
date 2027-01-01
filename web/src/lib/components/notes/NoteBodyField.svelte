<script lang="ts">
  import { MentionTextarea, type MentionOption } from '@kenn-io/kit-ui';
  import type { APIClient } from '../../api/client';
  import { listDirectoryPeople } from '../../api/generated/api/api';
  import { mentionToken } from '../../notes/body';

  let { client, personID, value = $bindable(''), placeholder = '', disabled = false }:
    { client: APIClient; personID: number; value?: string; placeholder?: string; disabled?: boolean } = $props();

  async function search(query: string): Promise<MentionOption[]> {
    // One more than the menu shows, because this page's person is left out.
    const { data } = await listDirectoryPeople({ q: query || undefined, limit: 9 }, client);
    return (data?.people ?? []).filter((person) => person.id !== personID).map((person) => {
      const name = person.display_name || `Person ${person.id}`;
      return { id: String(person.id), label: name, insert: mentionToken(name, person.id) };
    });
  }
</script>

<MentionTextarea bind:value {search} trigger="@" rows={3} {placeholder} ariaLabel="Note" {disabled}>
  {#snippet option(item)}<span class="name">{item.label}</span>{/snippet}
</MentionTextarea>

<style>
  .name { overflow: hidden; font-size: var(--type-body-size); line-height: calc(var(--list-item-h) - 2 * var(--space-2)); text-overflow: ellipsis; white-space: nowrap; }
</style>
