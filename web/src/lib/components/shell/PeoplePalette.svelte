<script lang="ts">
  import { CommandPalette, debounce, showFlash, type PaletteCommand, type PaletteLeaf } from '@kenn-io/kit-ui';
  import ListFilter from '@lucide/svelte/icons/list-filter';
  import UserPlus from '@lucide/svelte/icons/user-plus';
  import Users from '@lucide/svelte/icons/users';
  import { untrack, type ComponentProps } from 'svelte';
  import type { APIClient } from '../../api/client';
  import { createStandalonePerson, listPersonGroups } from '../../api/generated/api/api';
  import { errorMessage } from '../../api/session.svelte';
  import {
    directoryFilters,
    FACET_FIELDS,
    facetValues,
    peopleListState,
    takeFacets,
    typedFacet,
    type Facet,
    type FacetField,
    type FacetValue,
  } from '../../commands/facets';
  import {
    canCreatePerson,
    findPalettePeople,
    personRow,
    searchesAddress,
    type PalettePerson,
    type RecentPeople,
  } from '../../commands/people-palette';
  import type { ExploreURLState } from '../../explore/models';
  import { localDate } from '../../timeline/format';

  const SEARCH_DEBOUNCE_MS = 120;
  const CREATE_ID = 'person:create';
  const PERSON_ID = 'person:';
  const SHOW_ALL_ID = 'people:all';
  const FILTER_ID = 'filter:';
  const VALUE_ID = 'facet:';
  const FILTER_ROWS: PaletteCommand[] = FACET_FIELDS.map(({ field, label, hint }) => ({
    id: `${FILTER_ID}${field}`,
    label,
    description: hint,
    icon: ListFilter,
    section: 'Filter people',
    keywords: 'filter',
    keepOpen: true,
  }));
  const NO_VALUE: Partial<Record<FacetField, string>> = {
    touch: 'Type overdue, due, listed or none',
    contacted: 'Type <30d or >6m (d, w, m or y) and a space',
  };
  type Props = Omit<ComponentProps<typeof CommandPalette>, 'query' | 'results' | 'loading' | 'tokens' | 'ontokenremove'> & {
    client: APIClient;
    recentPeople: RecentPeople;
    onopenperson: (personID: number) => void;
    onshowpeople: (state: Partial<ExploreURLState>) => void;
    oncreated: () => void;
  };
  let {
    open = $bindable(false),
    client,
    recentPeople,
    onopenperson,
    onshowpeople,
    oncreated,
    commands,
    fallbacks,
    onrun,
    ...palette
  }: Props = $props();

  let query = $state('');
  let facets = $state.raw<Facet[]>([]);
  let groups = $state.raw<ReadonlyArray<{ id: number; name: string }>>([]);
  const text = $derived(query.trim());
  const typing = $derived(open ? typedFacet(query) : null);
  // The directory drops punctuation, so text without a letter or digit would match unrelated people.
  const searchable = $derived(open && !typing && (text ? /[\p{L}\p{N}]/u.test(text) : facets.length > 0));
  const peopleKey = $derived(searchable ? JSON.stringify([text, facets]) : '');
  const valuesKey = $derived(typing ? JSON.stringify([typing.field, typing.partial]) : '');
  /** The last search's outcome. `people` is missing when it failed. */
  let answer = $state.raw<{ key: string; people?: PalettePerson[] }>();
  /** The last value list's outcome. `values` is missing when it failed. */
  let choices = $state.raw<{ key: string; field: FacetField; values?: FacetValue[] }>();
  // Rows for earlier text stay listed but disabled, so Enter cannot open one of them.
  const current = $derived(searchable && answer?.key === peopleKey ? answer : undefined);
  const listed = $derived(typing && choices?.field === typing.field ? choices : undefined);
  const today = () => localDate(new Date().toISOString(), Intl.DateTimeFormat().resolvedOptions().timeZone);

  function addFacets(added: Facet[]): void {
    for (const facet of added) facets = [...facets.filter((old) => old.field !== facet.field), facet];
  }

  $effect(() => {
    if (!open) {
      facets = [];
      query = '';
      return;
    }
    const taken = takeFacets(query, groups);
    if (!taken.facets.length) return;
    untrack(() => addFacets(taken.facets));
    query = taken.rest;
  });

  // A typed group needs its ID. Until the groups arrive it stays in the box, and then becomes a pill.
  const namesGroup = $derived(open && query.includes('group:'));
  $effect(() => {
    if (!namesGroup) return;
    const controller = new AbortController();
    // A failed request leaves the group in the box, where its value list says what failed.
    void listPersonGroups({ ...client, signal: controller.signal })
      .then(({ data }) => {
        if (data) groups = data.groups;
      })
      .catch(() => {});
    return () => controller.abort();
  });

  /** Asks the archive after a pause in typing. `done` gets nothing when the request fails. */
  function ask<T>(load: (signal: AbortSignal) => Promise<T>, done: (loaded?: T) => void): () => void {
    const controller = new AbortController();
    const request = debounce(async () => {
      const loaded = await load(controller.signal).catch(() => undefined);
      if (!controller.signal.aborted) done(loaded);
    }, SEARCH_DEBOUNCE_MS);
    request();
    return () => {
      request.cancel();
      controller.abort();
    };
  }

  $effect(() => {
    const key = peopleKey;
    if (!key) {
      answer = undefined;
      return;
    }
    const [asked, pills] = untrack(() => [text, facets] as const);
    return ask(
      (signal) => findPalettePeople(client, asked, directoryFilters(pills, today()), signal),
      (people) => (answer = { key, people }),
    );
  });

  $effect(() => {
    const key = valuesKey;
    if (!key) {
      choices = undefined;
      return;
    }
    const { field, partial } = untrack(() => typing!);
    return ask(
      (signal) => facetValues(client, field, partial, signal),
      (values) => (choices = { key, field, values }),
    );
  });

  const notice = (label: string, section: string, description?: string): PaletteCommand =>
    ({ id: 'palette:notice', label, description, section, disabled: true });

  function valueRows(field: FacetField): PaletteCommand[] {
    if (!listed) return [];
    const section = FACET_FIELDS.find((item) => item.field === field)!.label;
    const stale = listed.key !== valuesKey;
    // A failed or empty list for earlier text says nothing about this one.
    if (!listed.values?.length && stale) return [];
    if (!listed.values) return [notice("Couldn't load the values", section)];
    if (!listed.values.length) return [notice('No value matches', section, NO_VALUE[field])];
    return listed.values.slice(0, 20).map(({ facet, label, description }) => ({
      id: `${VALUE_ID}${facet.value}`,
      label,
      description,
      section,
      disabled: stale,
      keepOpen: true,
    }));
  }

  const paletteCommands = $derived([...commands, ...FILTER_ROWS]);

  const results = $derived.by((): PaletteCommand[] => {
    if (typing) return valueRows(typing.field);
    if (!text && !facets.length) return recentPeople.people.slice(0, 3).map((person) => personRow(person, 'Recent'));
    const typed = (command: PaletteCommand) => !command.disabled && command.label.trim().toLowerCase() === text.toLowerCase();
    // kit-ui prefixes and sections only the children it matches itself, so a hosted child carries both.
    const exact = paletteCommands.flatMap((command) =>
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
    if (current && !current.people) return [...exact, notice("Couldn't search people", 'People')];
    const people = (searchable ? answer?.people : undefined) ?? [];
    const rows = people.map((person) => ({ ...personRow(person, 'People'), disabled: !current }));
    if (!rows.length) {
      return current && facets.length ? [...exact, notice('No person matches the filters', 'People')] : exact;
    }
    const showAll = !searchesAddress(text) && peopleListState(facets, text, today());
    return [
      ...exact,
      ...rows,
      ...(showAll ? [{ id: SHOW_ALL_ID, label: 'Show all in People', icon: Users, section: 'People', disabled: !current }] : []),
    ];
  });

  function rowsAfterMatches(typed: string): PaletteLeaf[] {
    const rows = fallbacks?.(typed) ?? [];
    // A person outside the filters may already have the name.
    if (facets.length || !current?.people || !canCreatePerson(typed, current.people)) return rows;
    return [...rows, { id: CREATE_ID, label: `Create person "${typed}"`, icon: UserPlus, section: 'Create' }];
  }

  function openPerson(person: { id: number; label: string }): void {
    recentPeople.remember(person);
    onopenperson(person.id);
  }

  async function create(name: string): Promise<void> {
    const failed = "Couldn't create the person";
    try {
      const { data, error } = await createStandalonePerson({ name }, client);
      if (!data) throw new Error(errorMessage(error, failed));
      openPerson({ id: data.id, label: name });
      oncreated();
    } catch (cause: unknown) {
      showFlash(errorMessage(cause, failed), { tone: 'danger', durationMs: 8000 });
    }
  }

  function pick(id: string): void {
    const value = listed?.values?.find(({ facet }) => `${VALUE_ID}${facet.value}` === id);
    if (!value || !typing) return;
    const { rest } = typing;
    addFacets([value.facet]);
    query = rest;
  }

  function run(command: PaletteCommand, typed: string): void {
    if (command.id === CREATE_ID) void create(typed);
    else if (command.id === SHOW_ALL_ID) onshowpeople(peopleListState(facets, typed, today())!);
    else if (command.id.startsWith(FILTER_ID)) query = `${command.id.slice(FILTER_ID.length)}:`;
    else if (command.id.startsWith(VALUE_ID)) pick(command.id);
    else if (command.id.startsWith(PERSON_ID)) openPerson({ id: Number(command.id.slice(PERSON_ID.length)), label: command.label });
    else onrun(command, typed);
  }
</script>

<CommandPalette
  {...palette}
  bind:open
  bind:query
  commands={paletteCommands}
  {results}
  loading={typing ? listed?.key !== valuesKey : searchable && !current}
  tokens={facets.map(({ field, label }) => ({ id: field, label }))}
  ontokenremove={(id) => (facets = facets.filter((facet) => facet.field !== id))}
  fallbacks={rowsAfterMatches}
  onrun={run}
/>
