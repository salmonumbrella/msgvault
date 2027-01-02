<script module lang="ts">
  import { showFlash, type FlashTone } from '@kenn-io/kit-ui';
  import { removePersonGroupMembers } from '../../api/generated/api/api';
  import type { APIClient } from '../../api/client';
  import type { PersonGroup } from '../../api/generated/models';

  const GONE_GROUP = 'This group no longer exists.';
  const count = (people: number) => `${people.toLocaleString()} ${people === 1 ? 'person' : 'people'}`;

  // Module code, so Undo still works once the dialog and the Map are gone.
  function offerUndo(message: string, client: APIClient, group: PersonGroup, added: number[], tone?: FlashTone): void {
    // Stays until used or closed: this is the longest a timer can wait.
    const durationMs = 2_147_483_647;
    showFlash(message, { tone, durationMs, action: { label: 'Undo', onclick: () => void undo(client, group, added) } });
  }

  /** Takes out the people one addition put in, and nobody who was there before. */
  async function undo(client: APIClient, group: PersonGroup, added: number[]): Promise<void> {
    try {
      const { data, error } = await removePersonGroupMembers({ groupId: group.id }, { person_ids: added }, client);
      if (data) {
        const removed = data.removed_person_ids.length;
        showFlash(removed ? `Removed ${count(removed)} from ${group.name}` : `No one was removed from ${group.name}`);
        return;
      }
      if (error?.error === 'person_group_not_found') {
        // Group IDs are never reused, so no later try could succeed.
        showFlash(GONE_GROUP, { tone: 'danger' });
        return;
      }
    } catch {
      // No answer reads as any other failure.
    }
    offerUndo("Couldn't undo.", client, group, added, 'danger');
  }
</script>

<script lang="ts">
  import { foldText, matchesWords } from '@kenn-io/kit-ui';
  import { onMount } from 'svelte';
  import { addPersonGroupMembers, createPersonGroup, listPersonGroups } from '../../api/generated/api/api';
  import type { PlacedPerson } from '../../api/generated/models';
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

  const FIELD = 'Find or create a group';
  const REFUSALS: Record<string, string> = {
    person_group_name_taken: 'A group with this name exists. Choose it from the list.',
    person_group_not_found: GONE_GROUP,
    person_profile_not_found: 'No one was added: a person was deleted or merged.',
  };

  let groups = $state.raw<PersonGroup[]>([]);
  let loading = $state(true);
  let failed = $state(false);
  let query = $state('');
  let refused = $state('');
  let writing = $state(false);

  // Filtered here: with kit's own filtering, Enter would create the typed text before it took the first match.
  const options = $derived.by(() => {
    // Both read the query even with no groups: kit takes Enter only once an edit brings a new list.
    const matches = matchesWords(query);
    const typed = foldText(query.trim());
    const exact = query.trim().toLowerCase();
    const rank = (name: string) => Number(foldText(name) === typed) + Number(name.toLowerCase() === exact);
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
    writing = true;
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
          report(group, data.added_person_ids, ids.length);
          onclose();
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
    writing = false;
    // The group may have just been made, or deleted elsewhere.
    void load();
  }

  function report(group: PersonGroup, added: number[], sent: number): void {
    const already = sent - added.length;
    if (!added.length) {
      showFlash(`${count(already)} ${already === 1 ? 'is' : 'are'} already in ${group.name}`);
      return;
    }
    const were = already ? ` (${already.toLocaleString()} ${already === 1 ? 'was' : 'were'} already in it)` : '';
    offerUndo(`Added ${count(added.length)} to ${group.name}${were}`, client, group, added);
  }

  // Focus on the closed field lets typing start a search, and raises no touch keyboard.
  const focusField = (node: HTMLElement) => node.querySelector('button')?.focus();

  onMount(() => void load());
</script>

<Dialog title="Add to group" width="small" busy={writing} {onclose}>
  <p class="who">{label}</p>
  <div class="field" {@attach focusField}>
    <FieldPicker remote placeholder={FIELD} fallbackLabel={writing ? 'Adding…' : FIELD} value="" {options}
      disabled={!people.length} {loading} loadingLabel="Loading groups…" error={failed ? "Couldn't load groups." : ''}
      onretry={() => void load()} emptyLabel="Type a name for a new group" createLabel={'Create group "{query}"'}
      onquery={(text) => (query = text)} onselect={(name) => void add(name)} oncreate={(name) => void add(name)} />
  </div>
  {#snippet notice()}{#if refused}<InlineNotice message={refused} />{/if}{/snippet}
</Dialog>

<style>
  .who {
    margin: 0 0 var(--space-group);
  }

  /* Long names wrap. */
  .field :global(.kit-typeahead__option-label) {
    min-width: 0;
    overflow-wrap: anywhere;
    white-space: normal;
  }

  /* A name that wraps gets the space above and below that a one-line option has. */
  .field :global(.kit-typeahead__option) {
    padding-block: calc((var(--list-item-h) - var(--type-body-line)) / 2);
  }
</style>
