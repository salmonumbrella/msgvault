<script lang="ts">
  import { foldText, matchesWords, type NoticeTone } from '@kenn-io/kit-ui';
  import { onMount } from 'svelte';
  import type { APIClient } from '../../api/client';
  import { addPersonGroupMembers, createPersonGroup, listPersonGroups, removePersonGroupMembers } from '../../api/generated/api/api';
  import type { PersonGroup, PlacedPerson } from '../../api/generated/models';
  import Dialog from '../common/Dialog.svelte';
  import FieldPicker from '../common/FieldPicker.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';

  interface Props {
    client: APIClient;
    people: PlacedPerson[];
    /** The line that says who is being added. */
    label: string;
    /** An addition found a person gone, so the page should read its people again. */
    onstale: () => void;
    onclose: () => void;
  }

  let { client, people, label, onstale, onclose }: Props = $props();

  /** What one addition did, or what its Undo has since done. Undo is offered while `added` names anyone. */
  type Result = { group: PersonGroup; added: number[]; tone: NoticeTone; message: string };

  const FIELD = 'Find or create a group';
  const count = (people: number) => `${people.toLocaleString()} ${people === 1 ? 'person' : 'people'}`;
  // NFC, as an accented letter can also arrive as the letter and a combining accent. The case fold is kit's: ß reads as ss.
  const fold = (text: string) => text.normalize('NFC').toLowerCase().replace(/[^ı]+/gu, (s) => s.toUpperCase().toLowerCase());
  const REFUSALS: Record<string, string> = {
    person_group_name_taken: 'A group with this name exists. Choose it from the list.',
    person_group_not_found: 'This group no longer exists.',
    person_profile_not_found: 'No one was added: a person was deleted or merged.',
  };

  let groups = $state.raw<PersonGroup[]>([]);
  let loading = $state(true);
  let failed = $state(false);
  let query = $state('');
  let refused = $state('');
  let writing = $state<'' | 'Adding…' | 'Removing…'>('');
  /** Newest first, and gone with the dialog. */
  let results = $state<Result[]>([]);

  // Filtered here: with kit's own filtering, Enter would create the typed text before it took the first match.
  const options = $derived.by(() => {
    // Both read the query even with no groups: kit takes Enter only once an edit brings a new list.
    const matches = matchesWords(query);
    const typed = foldText(query.trim());
    const exact = fold(query.trim());
    const rank = (name: string) => Number(foldText(name) === typed) + Number(fold(name) === exact);
    return groups
      .filter((group) => matches([group.name]))
      // The group with the typed name comes first, so that Enter takes it, and accents count before they are dropped.
      .sort((a, b) => rank(b.name) - rank(a.name))
      .map(({ name }) => ({ name, label: name }));
  });

  async function load(): Promise<void> {
    loading = true;
    failed = false;
    try {
      const { data } = await listPersonGroups(client);
      if (data) groups = data.groups ?? [];
      else failed = true;
    } catch {
      failed = true;
    }
    loading = false;
  }

  /** Adds the people to the group with this name, which is made first if it isn't there. */
  async function add(name: string): Promise<void> {
    if (writing) return;
    writing = 'Adding…';
    refused = '';
    // Who was chosen, whatever becomes of the page while the requests are out.
    const ids = people.map((person) => person.id);
    let refusal = "Couldn't create the group.";
    /** Says that this try made the group, should the addition then fail. */
    let made = '';
    try {
      let group = groups.find((other) => other.name === name);
      let code: string | undefined;
      if (!group) {
        const created = await createPersonGroup({ name }, client);
        group = created.data;
        code = created.error?.error;
        if (group) made = `Created ${group.name}. `;
      }
      if (group) {
        refusal = "Couldn't add to the group.";
        const { data, error } = await addPersonGroupMembers({ groupId: group.id }, { person_ids: ids }, client);
        if (data) {
          results.unshift(report(group, data.added_person_ids, ids.length));
          // So that a group just made is in the list. No other write starts until it is, so no older read lands last.
          await load();
          writing = '';
          return;
        }
        code = error?.error;
      }
      if (code === 'person_profile_not_found') onstale();
      refusal = REFUSALS[code ?? ''] ?? refusal;
    } catch {
      // No answer reads as any other failure.
    }
    refused = made + refusal;
    // The group may have just been made, or deleted elsewhere.
    await load();
    writing = '';
  }

  function report(group: PersonGroup, added: number[], sent: number): Result {
    const already = sent - added.length;
    const were = already ? ` (${already.toLocaleString()} ${already === 1 ? 'was' : 'were'} already in it)` : '';
    return added.length
      ? { group, added, tone: 'success', message: `Added ${count(added.length)} to ${group.name}${were}` }
      : { group, added, tone: 'info', message: `${count(already)} ${already === 1 ? 'is' : 'are'} already in ${group.name}` };
  }

  /** Takes out the people one addition put in, and nobody who was there before. */
  async function undo(result: Result): Promise<void> {
    if (writing) return;
    writing = 'Removing…';
    refused = '';
    const { id, name } = result.group;
    // What stands if the answer is no, or never comes.
    let change: Partial<Result> = { tone: 'error', message: `Couldn't undo adding to ${name}.` };
    try {
      const { data, error } = await removePersonGroupMembers({ groupId: id }, { person_ids: result.added }, client);
      if (data) {
        const removed = data.removed_person_ids.length;
        const message = removed ? `Removed ${count(removed)} from ${name}` : `No one was removed from ${name}`;
        change = { added: [], tone: 'success', message };
      } else if (error?.error === 'person_group_not_found') {
        // Group IDs are never reused, so no later try could succeed.
        change = { added: [], tone: 'error', message: `The group ${name} no longer exists.` };
      }
    } catch {
      // No answer reads as any other failure.
    }
    Object.assign(result, change);
    await load();
    writing = '';
  }

  // Focus on the closed field lets typing start a search, and raises no touch keyboard.
  const focusField = (node: HTMLElement) => node.querySelector('button')?.focus();

  onMount(() => void load());
</script>

<Dialog title="Add to group" width="small" busy={!!writing} {onclose}>
  <p class="who">{label}</p>
  <div class="field" {@attach focusField}>
    <FieldPicker remote placeholder={FIELD} fallbackLabel={writing || FIELD} value="" {options}
      disabled={!people.length} loading={loading || !!writing} loadingLabel={writing || 'Loading groups…'} error={failed ? "Couldn't load groups." : ''}
      onretry={() => void load()} emptyLabel="Type a name for a new group" createLabel={'Create group "{query}"'}
      onquery={(text) => (query = text)} onselect={(name) => void add(name)} oncreate={(name) => void add(name)} />
  </div>
  {#snippet notice()}
    {#if refused || results.length}
      <div class="notices">
        {#if refused}<InlineNotice message={refused} />{/if}
        {#each results as result (result)}
          <InlineNotice tone={result.tone} message={result.message}
            actionLabel={result.added.length ? 'Undo' : undefined} onaction={() => void undo(result)} />
        {/each}
      </div>
    {/if}
  {/snippet}
</Dialog>

<style>
  .who {
    margin: 0 0 var(--space-group);
  }

  .notices {
    display: grid;
    gap: var(--space-group);
  }

  /* Long names wrap. */
  .field :global(.kit-typeahead__option-label) {
    white-space: normal;
  }

  /* A name that wraps gets the space above and below that a one-line option has. */
  .field :global(.kit-typeahead__option) {
    padding-block: calc((var(--list-item-h) - var(--type-body-line)) / 2);
  }
</style>
