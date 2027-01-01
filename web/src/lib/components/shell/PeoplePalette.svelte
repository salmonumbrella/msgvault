<script lang="ts">
  import { CommandPalette, debounce, showFlash, type PaletteCommand, type PaletteLeaf } from '@kenn-io/kit-ui';
  import ListFilter from '@lucide/svelte/icons/list-filter';
  import UserPlus from '@lucide/svelte/icons/user-plus';
  import Users from '@lucide/svelte/icons/users';
  import { untrack, type ComponentProps } from 'svelte';
  import type { APIClient } from '../../api/client';
  import { createStandalonePerson } from '../../api/generated/api/api';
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
    keywords: 'filter people',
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
  const text = $derived(query.trim());
  const typing = $derived(open ? typedFacet(query) : null);
  // Filtering lists only people and values: Enter before an answer must not run a command.
  // A filter being typed keeps the commands, or an open list such as Group by would close; none match `name:`.
  const filtering = $derived(!!typing || facets.length > 0);
  // The directory drops punctuation, so without pills, text with no letter or digit would match unrelated people.
  const searchable = $derived(open && !typing && (facets.length > 0 || /[\p{L}\p{N}]/u.test(text)));
  const peopleKey = $derived(searchable ? JSON.stringify([text, facets]) : '');
  const valuesKey = $derived(typing ? JSON.stringify([typing.field, typing.partial]) : '');
  /** The last search's outcome. `people` is missing when it failed. */
  let answer = $state.raw<{ key: string; day: string; people?: PalettePerson[] }>();
  /** The last value list's outcome. `values` is missing when it failed. */
  let choices = $state.raw<{ key: string; field: FacetField; values?: FacetValue[] }>();
  // Rows for earlier text stay listed but disabled, so Enter cannot open one of them.
  const current = $derived(searchable && answer?.key === peopleKey ? answer : undefined);
  const listed = $derived(typing && choices?.field === typing.field ? choices : undefined);

  function addFacets(added: Facet[]): void {
    for (const facet of added) facets = [...facets.filter((old) => old.field !== facet.field), facet];
  }

  $effect(() => {
    if (!open) {
      facets = [];
      query = '';
      return;
    }
    // A typed group needs its ID, which its own value list brings.
    const taken = takeFacets(query, listed?.field === 'group' && listed.key === valuesKey ? listed.values : []);
    if (!taken.facets.length) return;
    untrack(() => addFacets(taken.facets));
    query = taken.rest;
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
    // The Directory's date boundaries are UTC days. The answer keeps its day, so Show all matches it.
    const day = new Date().toISOString().slice(0, 10);
    return ask(
      (signal) => findPalettePeople(client, asked, directoryFilters(pills, day), signal),
      (people) => (answer = { key, day, people }),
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
    const none = notice('No value matches', section, NO_VALUE[field]);
    if (!listed.values.length) return [none];
    const rows = listed.values.slice(0, 20).map(({ facet, label, description }) => ({
      id: `${VALUE_ID}${facet.value}`,
      label,
      description,
      section,
      disabled: stale,
      keepOpen: true,
    }));
    // A finished value still in the box made no pill, whatever partly matches it.
    return typing!.finished && !stale ? [none, ...rows] : rows;
  }

  const paletteCommands = $derived(facets.length ? [] : [...commands, ...FILTER_ROWS]);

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
      return current && facets.length ? [notice('No person matches the filters', 'People')] : exact;
    }
    const showAll = !searchesAddress(text) && peopleListState(facets, text, answer!.day);
    return [
      ...exact,
      ...rows,
      ...(showAll ? [{ id: SHOW_ALL_ID, label: 'Show all in People', icon: Users, section: 'People', disabled: !current }] : []),
    ];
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
    else if (command.id === SHOW_ALL_ID) onshowpeople(peopleListState(facets, typed, answer!.day)!);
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
  fallbacks={filtering ? undefined : rowsAfterMatches}
  placeholder={facets.length ? 'Name…' : palette.placeholder}
  onrun={run}
/>
