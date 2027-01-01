<script lang="ts">
  import { MentionTextarea, type MentionOption } from '@kenn-io/kit-ui';
  import type { APIClient } from '../../api/client';
  import { listDirectoryPeople } from '../../api/generated/api/api';
  import { mentionToken } from '../../notes/body';

  let { client, personID, value = $bindable(''), placeholder = '', disabled = false, onpaste }:
    { client: APIClient; personID: number; value?: string; placeholder?: string; disabled?: boolean; onpaste?: (event: ClipboardEvent) => void } = $props();

  async function search(query: string): Promise<MentionOption[]> {
    // One more than the menu shows, because this page's person is left out.
    const { data } = await listDirectoryPeople({ q: query || undefined, limit: 9 }, client);
    return (data?.people ?? []).filter((person) => person.id !== personID).map((person) => {
      const name = person.display_name || `Person ${person.id}`;
      return { id: String(person.id), label: name, meta: person.organizations.join(', '), insert: mentionToken(name, person.id) };
    });
  }
</script>

<MentionTextarea bind:value {search} trigger="@" rows={3} {placeholder} ariaLabel="Note" class="note-body" {disabled} {onpaste}>
  {#snippet option(item)}<span class="name">{item.label}</span>{#if item.meta}<span class="meta">{item.meta}</span>{/if}{/snippet}
</MentionTextarea>

<style>
  /* The text size of the fields beside it; Kit's own rule outranks the app's textarea rule. */
  :global(.note-body textarea.kit-mention__textarea) { font-size: var(--field-text-size); }
  .name, .meta { overflow: hidden; font-size: var(--type-body-size); line-height: calc(var(--list-item-h) - 2 * var(--space-2)); text-overflow: ellipsis; white-space: nowrap; }
  /* The organizations give way before the name does. */
  .name { flex: none; max-width: 100%; }
  .meta { min-width: 0; color: var(--text-muted); font-size: var(--type-meta-size); }
</style>
