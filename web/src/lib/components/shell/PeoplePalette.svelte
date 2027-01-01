<script lang="ts">
  import {
    CommandPalette,
    formatShortcutKeys,
    showFlash,
    type PaletteCommand,
    type PaletteHint,
    type PaletteLeaf,
  } from '@kenn-io/kit-ui';
  import ListFilter from '@lucide/svelte/icons/list-filter';
  import NotebookPen from '@lucide/svelte/icons/notebook-pen';
  import UserPlus from '@lucide/svelte/icons/user-plus';
  import Users from '@lucide/svelte/icons/users';
  import { untrack, type ComponentProps } from 'svelte';
  import type { APIClient } from '../../api/client';
  import { createStandalonePerson } from '../../api/generated/api/api';
  import { errorMessage } from '../../api/session.svelte';
  import { ask } from '../../commands/ask';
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
  import { LogMode } from '../../commands/log-mode.svelte';
  import {
    canCreatePerson,
    findPalettePeople,
    notice,
    personRow,
    searchesAddress,
    uniquelyNamed,
    type PalettePerson,
    type PersonAction,
    type PersonCommand,
    type RecentPeople,
  } from '../../commands/people-palette';
  import { groupRows, listRows, type Outcome, type PickerCommand } from '../../commands/pickers';
  import type { ExploreURLState } from '../../explore/models';
  import { loadContactList } from '../../people/contact-list';
  import InlineNotice from '../common/InlineNotice.svelte';
  import NoteComposer from '../notes/NoteComposer.svelte';
  import PersonPeek from './PersonPeek.svelte';

  const CREATE_ID = 'person:create';
  const PERSON_ID = 'person:';
  const LOG_ID = 'note:log';
  const PICKER_NAMES = { group: 'Add to group', list: 'Keep in touch' };
  const LOG_ROW: PaletteCommand =
    { id: LOG_ID, label: 'Log a note', icon: NotebookPen, section: 'Actions', keywords: 'log note', keepOpen: true };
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
    /** The palette wrote something about people; `personID` names whom, when it was someone known. */
    onchanged: (personID?: number) => void;
    /** A group write from the palette ended. One that failed part way may still have made the group. */
    ongroupschanged?: () => void;
  };
  /** A list that takes the search's place. `query` is the search text set aside meanwhile. */
  interface Picker { person: PalettePerson; kind: 'group' | 'list'; query: string }
  interface Message { text: string; tone?: 'error'; undo?: () => void }
  let {
    open = $bindable(false),
    client,
    recentPeople,
    onopenperson,
    onshowpeople,
    onchanged,
    ongroupschanged,
    commands,
    fallbacks,
    onrun,
    ...palette
  }: Props = $props();

  let query = $state('');
  let facets = $state.raw<Facet[]>([]);
  /** Whose note form takes the place of the rows. */
  let noteFor = $state.raw<PalettePerson>();
  let picker = $state.raw<Picker>();
  /** The picker whose choice is being written. */
  let writing = $state.raw<Picker>();
  /** The contact list picker's answer. `list` is missing when it failed. */
  let contact = $state.raw<{ list?: Awaited<ReturnType<typeof loadContactList>> }>();
  let message = $state.raw<Message>();
  /** Counts writes, so that the people shown are read again after one. */
  let version = $state(0);
  const log = new LogMode({
    get client() { return client; },
    // An open picker alone owns the typed text, even one that starts with `>`.
    query: () => (picker ? '' : query),
    setQuery: (next) => (query = next),
    recent: () => recentPeople.people,
  });
  const text = $derived(query.trim());
  const typing = $derived.by(() => {
    if (!open || log.active) return null;
    if (!picker) return typedFacet(query);
    return picker.kind === 'group' ? { field: 'group' as const, partial: query, finished: false, rest: '' } : null;
  });
  // Filtering lists only people and values: Enter before an answer must not run a command.
  // A filter being typed keeps the commands, or an open list such as Group by would close; none match `name:`.
  const filtering = $derived(!!typing || facets.length > 0);
  // The directory drops punctuation, so without pills, text with no letter or digit would match unrelated people.
  const searchable = $derived(
    open && !picker && !log.active && !typing && (facets.length > 0 || /[\p{L}\p{N}]/u.test(text)),
  );
  const peopleKey = $derived(searchable ? JSON.stringify([text, facets, version]) : '');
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
      noteFor = picker = message = undefined;
      return;
    }
    if (picker || log.active) return;
    // A typed group needs its ID, which its own value list brings.
    const taken = takeFacets(query, listed?.field === 'group' && listed.key === valuesKey ? listed.values : []);
    if (!taken.facets.length) return;
    untrack(() => addFacets(taken.facets));
    query = taken.rest;
  });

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

  $effect(() => {
    const chosen = picker;
    contact = undefined;
    if (chosen?.kind !== 'list') return;
    return ask(
      (signal) => loadContactList(client, chosen.person.id, chosen.person.label, signal),
      (list) => (contact = { list }),
    );
  });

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

  function pickerRows({ kind, person }: Picker): PaletteCommand[] {
    if (kind === 'list') {
      if (!contact) return [];
      return contact.list ? listRows(person, contact.list, query) : [notice("Couldn't load contact lists")];
    }
    if (!listed) return [];
    const stale = listed.key !== valuesKey;
    if (!listed.values) return stale ? [] : [notice("Couldn't load the groups")];
    return groupRows(client, person, listed.values, query.trim(), stale);
  }

  const paletteCommands = $derived(facets.length ? [] : [...commands, LOG_ROW, ...FILTER_ROWS]);

  const results = $derived.by((): PaletteCommand[] => {
    if (picker) {
      const busy = writing === picker;
      return pickerRows(picker).map((row) => ({ ...row, disabled: row.disabled || busy, keepOpen: true }));
    }
    if (log.active) return log.rows;
    if (typing) return valueRows(typing.field);
    if (!text && !facets.length) return uniquelyNamed(recentPeople.people).slice(0, 3).map((person) => personRow(person, 'Recent'));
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

  function say(next: Message): void {
    // The palette covers a flash, so only an answer that arrives after it closed uses one.
    if (open) message = next;
    else {
      showFlash(next.text, {
        tone: next.tone && 'danger',
        durationMs: 8000,
        action: next.undo && { label: 'Undo', onclick: next.undo },
      });
    }
  }

  /** Says how a write went. `personID` is whose lists and page it changed. */
  async function write(work: Promise<Outcome | undefined>, failed: string, personID?: number, groups = false): Promise<void> {
    try {
      const outcome = await work;
      if (!outcome) return;
      const { undo } = outcome;
      say({ text: outcome.message, undo: undo && (() => void write(undo(), "Couldn't undo", personID, groups)) });
      if (personID === undefined) return;
      version++;
      onchanged(personID);
    } catch (cause: unknown) {
      say({ text: errorMessage(cause, failed), tone: 'error' });
    } finally {
      if (groups) ongroupschanged?.();
    }
  }

  function undoFromBar(undo: () => void): void {
    // A keyboard Undo has the focus on a button that leaves with its message; the search box is the first input.
    document.activeElement?.closest('[role="dialog"]')?.querySelector('input')?.focus();
    message = undefined;
    undo();
  }

  async function create(name: string): Promise<void> {
    const failed = "Couldn't create the person";
    try {
      const { data, error } = await createStandalonePerson({ name }, client);
      if (!data) throw new Error(errorMessage(error, failed));
      openPerson({ id: data.id, label: name });
      onchanged();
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

  function leavePicker(): void {
    if (!picker) return;
    query = picker.query;
    picker = undefined;
  }

  function choose(row: PaletteCommand): void {
    const asked = picker!;
    writing = asked;
    const failed = asked.kind === 'group' ? "Couldn't add to the group" : "Couldn't change the contact list";
    void write((row as PickerCommand).pick(), failed, asked.person.id, asked.kind === 'group').then(() => {
      if (picker === asked) leavePicker();
    });
  }

  function act(person: PalettePerson, action: PersonAction): void {
    if (action === 'open') openPerson(person);
    // A copy for each form, so that a save can tell its own form from one opened later.
    else if (action === 'note') noteFor = { ...person };
    else {
      picker = { person, kind: action, query };
      query = '';
    }
  }

  function noteSaved(person: PalettePerson): (saved: string) => void {
    return (saved) => {
      say({ text: saved === 'Note saved' ? `Note saved for ${person.label}` : `${person.label}: ${saved}` });
      if (noteFor?.id === person.id) noteFor = undefined;
      onchanged(person.id);
    };
  }

  /** An open form shows its own failure. */
  function noteFailed(person: PalettePerson): (failed: string) => void {
    return (failed) => {
      if (noteFor !== person) say({ text: `${person.label}: ${failed}`, tone: 'error' });
    };
  }

  function run(command: PaletteCommand, typed: string): void {
    message = undefined;
    const { person } = command as Partial<PersonCommand>;
    if (picker) choose(command);
    else if (log.active) void write(log.run(person!), "Couldn't save the note", person!.id);
    // An action's ID ends in its name; the row itself opens the person.
    else if (person) act(person, (command.id.split(':')[2] ?? 'open') as PersonAction);
    else if (command.id === CREATE_ID) void create(typed);
    else if (command.id === LOG_ID) query = '> ';
    else if (command.id === SHOW_ALL_ID) onshowpeople(peopleListState(facets, typed, answer!.day)!);
    else if (command.id.startsWith(FILTER_ID)) query = `${command.id.slice(FILTER_ID.length)}:`;
    else if (command.id.startsWith(VALUE_ID)) pick(command.id);
    else onrun(command, typed);
  }

  /** The footer names the keys that work on the highlighted row. */
  function hints(row?: PaletteCommand): PaletteHint[] {
    const esc = { keys: ['esc'], label: log.discarding ? 'discard' : noteFor || picker ? 'back' : 'close' };
    if (noteFor) return [{ keys: formatShortcutKeys('mod+enter'), label: 'save' }, esc];
    if (row?.actions) {
      return [{ keys: ['↵'], label: 'open' }, { keys: ['→'], label: 'actions' }, { keys: ['⇧'], label: 'details' }, esc];
    }
    if (row?.combo && row.id.startsWith(PERSON_ID)) {
      return [{ keys: ['O', 'N', 'L', 'T'], label: '' }, { keys: ['←'], label: 'back' }];
    }
    if (log.active) return row ? [{ keys: ['↵'], label: log.ready ? 'save' : 'choose' }, esc] : [esc];
    return [{ keys: ['↑', '↓'], label: 'navigate' }, { keys: ['↵'], label: picker ? 'choose' : 'run' }, esc];
  }

  const loading = $derived.by(() => {
    if (picker?.kind === 'list') return !contact;
    if (log.active) return log.loading;
    return typing ? listed?.key !== valuesKey : searchable && !current;
  });
  const tokens = $derived.by(() => {
    if (picker) return [{ id: 'picker', label: `${PICKER_NAMES[picker.kind]}: ${picker.person.label}` }];
    return log.active ? [] : facets.map(({ field, label }) => ({ id: field as string, label }));
  });
  const placeholder = $derived.by(() => {
    if (picker) return picker.kind === 'group' ? 'Group name…' : 'Contact list…';
    return facets.length ? 'Name…' : palette.placeholder;
  });
</script>

{#snippet noteView()}
  <!-- An item of `each` keeps its person for a save that ends after the form is gone. -->
  {#each noteFor ? [noteFor] : [] as person (person.id)}
    <div class="note" {@attach (node) => node.querySelector('textarea')?.focus()}>
      <p>Note about {person.label}</p>
      <NoteComposer {client} personID={person.id} onAnnounce={noteSaved(person)}
        onFailure={noteFailed(person)} />
    </div>
  {/each}
{/snippet}

{#snippet messageBar()}
  <div class="message">
    {#if log.discarding}
      <InlineNotice tone="warning" message="Press Escape again to discard the note" />
    {:else if message}
      {@const undo = message.undo}
      <InlineNotice tone={message.tone ?? 'success'} message={message.text}
        actionLabel={undo ? 'Undo' : undefined} onaction={undo && (() => undoFromBar(undo))} />
    {/if}
  </div>
{/snippet}

{#snippet peek(row: PaletteCommand)}{#if 'person' in row}<PersonPeek {client} person={(row as PersonCommand).person} />{/if}{/snippet}

<CommandPalette
  {...palette}
  bind:open
  bind:query
  commands={picker || log.active ? [] : paletteCommands}
  {results}
  {loading}
  {tokens}
  ontokenremove={(id) => (picker ? leavePicker() : (facets = facets.filter((facet) => facet.field !== id)))}
  fallbacks={picker || log.active || filtering ? undefined : rowsAfterMatches}
  {placeholder}
  {hints}
  {peek}
  view={noteFor ? noteView : undefined}
  onviewclose={() => (noteFor = undefined)}
  toolbar={log.discarding || message ? messageBar : undefined}
  onbeforeclear={(text) => log.mayClear(text)}
  onrun={run}
/>

<style>
  .note { display: flex; flex-direction: column; gap: var(--space-group); }
  .note p { margin: 0; color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .message { min-width: 0; flex: 1; }
</style>
