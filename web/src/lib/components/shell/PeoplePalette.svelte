<script lang="ts">
  import { CommandPalette, debounce, showFlash, type PaletteCommand, type PaletteLeaf } from '@kenn-io/kit-ui';
  import UserPlus from '@lucide/svelte/icons/user-plus';
  import type { ComponentProps } from 'svelte';
  import type { APIClient } from '../../api/client';
  import { createStandalonePerson } from '../../api/generated/api/api';
  import { errorMessage } from '../../api/session.svelte';
  import {
    canCreatePerson,
    findPalettePeople,
    personRow,
    type PalettePerson,
    type RecentPeople,
  } from '../../commands/people-palette';

  const SEARCH_DEBOUNCE_MS = 120;
  const CREATE_ID = 'person:create';
  const PERSON_ID = 'person:';
  type Props = Omit<ComponentProps<typeof CommandPalette>, 'query' | 'results' | 'loading'> & {
    client: APIClient;
    recentPeople: RecentPeople;
    onopenperson: (personID: number) => void;
    oncreated: () => void;
  };
  let {
    open = $bindable(false),
    client,
    recentPeople,
    onopenperson,
    oncreated,
    commands,
    fallbacks,
    onrun,
    ...palette
  }: Props = $props();

  let query = $state('');
  const text = $derived(query.trim());
  // The directory drops punctuation, so text without a letter or digit would match unrelated people.
  const searchable = $derived(open && /[\p{L}\p{N}]/u.test(text));
  /** The last search's outcome. `people` is missing when it failed. */
  let answer = $state.raw<{ text: string; people?: PalettePerson[] }>();
  // Rows for earlier text stay listed but disabled, so Enter cannot open one of them.
  const current = $derived(searchable && answer?.text === text ? answer : undefined);

  $effect(() => {
    if (!searchable) {
      answer = undefined;
      return;
    }
    const asked = text;
    const controller = new AbortController();
    const search = debounce(async () => {
      let people: PalettePerson[] | undefined;
      try {
        people = await findPalettePeople(client, asked, controller.signal);
      } catch {
        people = undefined;
      }
      if (!controller.signal.aborted) answer = { text: asked, people };
    }, SEARCH_DEBOUNCE_MS);
    search();
    return () => {
      search.cancel();
      controller.abort();
    };
  });

  const results = $derived.by((): PaletteCommand[] => {
    if (!text) return recentPeople.people.slice(0, 3).map((person) => personRow(person, 'Recent'));
    const typed = (command: PaletteCommand) => !command.disabled && command.label.trim().toLowerCase() === text.toLowerCase();
    // kit-ui prefixes and sections only the children it matches itself, so a hosted child carries both.
    const exact = commands.flatMap((command) =>
      command.disabled
        ? []
        : [
            ...(typed(command) ? [command] : []),
            ...(command.children ?? []).filter(typed).map((child) => ({
              ...child,
              label: `${command.label} › ${child.label}`,
              section: child.section ?? command.section,
            })),
          ],
    );
    if (current && !current.people) {
      return [...exact, { id: 'person:failed', label: "Couldn't search people", section: 'People', disabled: true }];
    }
    const people = (searchable ? answer?.people : undefined) ?? [];
    return [...exact, ...people.map((person) => ({ ...personRow(person, 'People'), disabled: !current }))];
  });

  function rowsAfterMatches(typed: string): PaletteLeaf[] {
    const rows = fallbacks?.(typed) ?? [];
    if (!current?.people || !canCreatePerson(typed, current.people)) return rows;
    return [...rows, { id: CREATE_ID, label: `Create person "${typed}"`, icon: UserPlus, section: 'Create' }];
  }

  function openPerson(person: { id: number; label: string }): void {
    recentPeople.remember(person);
    onopenperson(person.id);
  }

  async function create(name: string): Promise<void> {
    const failed = "Couldn't create the person";
    const report = (message: string) => showFlash(message, { tone: 'danger', durationMs: 8000 });
    try {
      const { data, error } = await createStandalonePerson({ name }, client);
      if (!data) {
        report(errorMessage(error, failed));
        return;
      }
      openPerson({ id: data.id, label: name });
      oncreated();
    } catch (cause: unknown) {
      report(errorMessage(cause, failed));
    }
  }

  function run(command: PaletteCommand, typed: string): void {
    if (command.id === CREATE_ID) void create(typed);
    else if (command.id.startsWith(PERSON_ID)) openPerson({ id: Number(command.id.slice(PERSON_ID.length)), label: command.label });
    else onrun(command, typed);
  }
</script>

<CommandPalette {...palette} bind:open bind:query {commands} {results} loading={searchable && !current} fallbacks={rowsAfterMatches} onrun={run} />
