<script lang="ts" module>
  // The last write that finished after its groups left the page, so that those now there read again.
  let answered = $state.raw<{ personID: number; refusal?: string } | null>(null);
</script>

<script lang="ts">
  import { Chip, ChipStack, IconButton, Typeahead } from '@kenn-io/kit-ui';
  import X from '@lucide/svelte/icons/x';
  import { onDestroy, untrack } from 'svelte';
  import { addPersonGroupMembers, createPersonGroup, listPersonGroups, listPersonGroupsForPerson, removePersonGroupMembers } from '../../api/generated/api/api';
  import type { APIClient } from '../../api/client';
  import type { Person, PersonGroup } from '../../api/generated/models';
  import { focusAfterRemove } from '../../people/person-header';
  import InlineNotice from '../common/InlineNotice.svelte';
  import { trimAttributeText } from '../../directory/attribute-text';

  /** A saved person's groups. A merge or a split reloads `person`, which reads them again. */
  let { client, person }: { client: APIClient; person: Person } = $props();

  const refusals: Record<string, string> = { person_group_name_taken: 'A group with this name exists', person_group_not_found: 'This group no longer exists', person_profile_not_found: 'This person no longer exists' };
  // Group names are unique ignoring case and outer spaces, compared as the server folds them: ẞ is ss, ς is σ, and ı isn't i.
  const fold = (name: string) => trimAttributeText(name).normalize('NFC').toLowerCase()
    .replace(/[^ı]+/gu, part => part.toUpperCase().toLowerCase()).replaceAll('ς', 'σ');

  let groups = $state.raw<PersonGroup[]>([]);
  let joined = $state.raw<PersonGroup[]>([]);
  let loaded = $state(false);
  let failed = $state(false);
  let refused = $state('');
  let writing = $state(false);
  let query = $state('');
  let root = $state<HTMLDivElement>();
  let reading: AbortController | undefined;
  let gone = false;

  const named = $derived(groups.some(group => fold(group.name) === fold(query)));
  // The group with the typed name comes first, so that Enter takes it. It is listed even when the person is in it,
  // so that Enter joins no similar group. A typed name can't hold a newline, so an option's name is never mistaken
  // for one.
  const options = $derived.by(() => {
    // Read even with no groups: kit takes Enter only once an edit brings a new list.
    const typed = fold(query);
    const isJoined = (group: PersonGroup) => joined.some(other => other.id === group.id);
    return groups
      .filter(group => fold(group.name).includes(typed) && (fold(group.name) === typed || !isJoined(group)))
      .sort((a, b) => Number(fold(b.name) === typed) - Number(fold(a.name) === typed))
      .map(group => ({ name: `\n${group.id}`, label: group.name, meta: isJoined(group) ? 'Added' : undefined }));
  });

  const addButton = () => root?.querySelector<HTMLElement>('.add');

  async function load(): Promise<void> {
    reading?.abort();
    const abort = reading = new AbortController();
    const request = { ...client, signal: abort.signal };
    failed = false;
    const [all, own] = await Promise.all([listPersonGroups(request), listPersonGroupsForPerson({ id: person.id }, request)])
      .catch(() => []);
    if (abort.signal.aborted) return;
    if (!all?.data || !own?.data) { failed = true; return; }
    groups = all.data.groups ?? [];
    joined = own.data.groups ?? [];
    loaded = true;
  }
  $effect(() => {
    const id = person.id, answer = answered; // A merge or a split replaces `person`, which runs this again.
    untrack(() => {
      void load();
      if (answer?.personID !== id || !answer.refusal) return;
      refused = answer.refusal;
      answer.refusal = undefined; // Said once.
    });
  });
  onDestroy(() => { gone = true; reading?.abort(); });

  /** Sends a change, or says why it was refused. True when it read the groups again, with the controls held until then. */
  async function change(fallback: string, send: () => Promise<{ error?: { error?: string }; response: Response }>): Promise<boolean> {
    const personID = person.id;
    writing = true;
    refused = '';
    try {
      const result = await send();
      if (!result.response.ok) {
        refused = refusals[result.error?.error ?? ''] ?? fallback;
        // The group was deleted elsewhere: reading again drops its chip and its option.
        if (result.error?.error !== 'person_group_not_found') return false;
      }
      if (gone) return false;
      await load();
      return true;
    } catch {
      refused = fallback;
    } finally {
      writing = false;
      if (gone) answered = { personID, refusal: refused || undefined };
    }
    return false;
  }

  /** `value` is an option's name, or the name typed for a new group. */
  async function add(value: string): Promise<void> {
    const personID = person.id; // Another person may be open by the time a new group is made.
    const join = (groupId: number) => addPersonGroupMembers({ groupId }, { person_ids: [personID] }, client);
    await change("Couldn't add to the group.", async () => {
      if (value.startsWith('\n')) return join(Number(value.slice(1)));
      const created = await createPersonGroup({ name: value }, client);
      if (created.data) return join(created.data.id);
      if (created.error?.error !== 'person_group_name_taken') return created;
      // Someone made the group after the list was read.
      const taken = (await listPersonGroups(client)).data?.groups?.find(group => fold(group.name) === fold(value));
      return taken ? join(taken.id) : created;
    });
  }

  async function remove(group: PersonGroup, index: number): Promise<void> {
    if (!await change("Couldn't remove from the group.", () => removePersonGroupMembers({ groupId: group.id }, { person_ids: [person.id] }, client))) return;
    await focusAfterRemove(root, '.kit-chip__trailing button', index, addButton);
  }
</script>

<div class="groups" bind:this={root}>
  <ChipStack items={joined} maxVisible={8} size="sm" ariaLabel="Groups" key={group => group.id}>
    {#snippet chip(group, index)}
      <Chip size="sm" tone="info" uppercase={false}>
        {group.name}
        {#snippet trailing()}
          <IconButton size="sm" ariaLabel={`Remove from ${group.name}`} ariaDisabled={writing} onclick={() => void remove(group, index)}><X size={12} aria-hidden="true" /></IconButton>
        {/snippet}
      </Chip>
    {/snippet}
  </ChipStack>
  <Typeahead {options} value="" remote allowCustom={!named} customLabel={'Create group "{query}"'} fallbackLabel="Add to group" placeholder="Find or create a group"
    emptyLabel="Type a name for a new group" onquery={text => query = text} onselect={value => void add(value)}>
    {#snippet trigger({ attachment })}
      <button class="add kit-control-states" type="button" aria-disabled={writing || !loaded} {@attach attachment}>+ group</button>
    {/snippet}
  </Typeahead>
  {#if failed}<div class="notice"><InlineNotice message="Couldn't load groups." actionLabel="Retry" onaction={() => { addButton()?.focus(); void load(); }} /></div>{/if}
  {#if refused}<div class="notice"><InlineNotice message={refused} /></div>{/if}
</div>

<style>
  /* The chips, + group and any notice wrap in the caller's row. */
  .groups { display: contents; }
  .notice { flex-basis: 100%; }
  .groups :global(.kit-typeahead__option-label) { min-width: 0; overflow-wrap: anywhere; white-space: normal; }
  /* A name that wraps gets the space above and below that a one-line option has. */
  .groups :global(.kit-typeahead__option) { padding-block: calc((var(--list-item-h) - var(--type-body-line)) / 2); }
</style>
