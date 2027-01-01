<script lang="ts">
  import { appShortcuts, ROOT_SCOPE, Button, ConfirmDialog, dismissFlash, showFlash, NumberInput, PageHeader, TextInput, SelectDropdown, type FilterDropdownSection } from '@kenn-io/kit-ui';
  import { RelationshipsHTTPRequestCadence as Cadence } from '../../api/generated/models/relationshipsHTTPRequestCadence';
  import { clearedPeopleFilters, DUE_WITHIN_MAX, validDueWithin } from '../../explore/models';
  import { addPersonGroupMembers, deletePerson, listPersonGroups, removePersonGroupMembers, setPeopleArchive } from '../../api/generated/api/api';
  import type { PersonGroup } from '../../api/generated/models';
  import { errorMessage } from '../../api/session.svelte';
  import { CONTACT_LISTS, writeContactLists } from '../../people/keep-in-touch';
  import PeopleBulkActions from './PeopleBulkActions.svelte';
  import { onMount, tick, untrack } from 'svelte';
  import type { RelationshipsController, RelationshipsMergeContext } from '../../relationships/controller.svelte';
  import type { DirectoryController } from '../../directory/controller.svelte';
  import { PRIMARY_CHANNELS, channelLabel, contactStateLabel, formatDay, cadenceLabel, frequencyLabel } from '../../directory/labels';
  import type { RelationshipRow } from '../../relationships/models';
  import type { DomainSummary, PersonSummary, ExploreURLState, FileSearchSort, FileMIMEFamily } from '../../explore/models';
  import { ExploreSelectionState } from '../../explore/state.svelte';
  import type { ValidatedPersonMergeRequired, PersonMergeSuccess } from '../../directory/person-merge';
  import PersonBindingConflictModal from '../directory/PersonBindingConflictModal.svelte';
  import SplitPane from '../layout/SplitPane.svelte';
  import PeopleList, { type PeopleRow } from './PeopleList.svelte';
  import { messageCount } from '../../util/format';
  import PossibleDuplicates from './PossibleDuplicates.svelte';
  import type { DirectoryReviewController } from '../../directory/review-controller.svelte';
  import PersonPage from './PersonPage.svelte';
  import { RELATIONSHIP_DAY_HISTORY_KEY, relationshipDayHistory } from '../../relationships/reader-history';
  import type { ComponentProps } from 'svelte';

  type PageProps = Omit<ComponentProps<typeof PersonPage>, 'directory' | 'onRecordDeleted' | 'onSplitCommitted' | 'onIdentityChange' | 'onBack' | 'onReconcilePersonMerge' | 'details' | 'selectedDate' | 'domainYear' | 'sort' | 'filenameQuery' | 'mimeFamilies'>;
  let { reviews, onDuplicatesChanged, directory, urlState, restorationEpoch = 0, onNavigate, onReplaceNavigation, onDraftNavigation, onShowAllChange, ...page }:
    PageProps & { reviews: DirectoryReviewController; onDuplicatesChanged: () => void; directory: DirectoryController; urlState: ExploreURLState; restorationEpoch?: number; onReplaceNavigation: (patch: Partial<ExploreURLState>) => void;
      onNavigate: (patch: Partial<ExploreURLState>) => void; onDraftNavigation: (patch: Partial<ExploreURLState>) => void; onShowAllChange: (value: boolean) => void } = $props();
  const query = $derived(urlState.identityQuery ?? '');
  const controller = $derived(page.controller);
  const facet = $derived(urlState.relationshipFacet);
  const showAll = $derived(urlState.relationshipShowAll);
  const cadence = $derived(urlState.relationshipCadence);
  let dueDraft = $state<number | null>(null);
  $effect(() => { void urlState.relationshipCadence; dueDraft = urlState.relationshipDueWithinDays; });
  const validDue = (value: number | null): boolean => value === null || validDueWithin(value);
  const invalidDue = $derived(cadence === 'due' && !validDue(dueDraft));
  function clearCadence(): void { onNavigate({ relationshipCadence: '', relationshipDueWithinDays: null }); }
  function changeDue(value: number | null): void {
    dueDraft = value;
    if (validDue(value)) onDraftNavigation({ relationshipDueWithinDays: value });
  }
  const cadenceOptions = [
    { value: Cadence.overdue, label: 'Overdue' }, { value: Cadence.due, label: 'Due' },
    { value: Cadence.no_list, label: 'No list' }, { value: Cadence.unknown, label: 'Due date unknown' },
  ] as const;
  const selection = new ExploreSelectionState();
  let root = $state<HTMLElement>();
  let narrow = $state(false);
  let details = $state(false);
  let selectedDate = $state<string | null>(null);
  let domainYear = $state<number | null>(null);
  let fileSort = $state<FileSearchSort>({ field: 'occurred_at', direction: 'desc' });
  let filenameQuery = $state('');
  let mimeFamilies = $state<FileMIMEFamily[]>([]);
  const target = $derived(page.target);
  // Each history entry keeps its own day: Back restores that entry's day, even for the same target.
  $effect(() => { void page.target; untrack(() => selectedDate = relationshipDayHistory(window.history.state, 'relationships', page.target)); });
  $effect(() => { const target = untrack(() => page.target); window.history.replaceState({ ...window.history.state, [RELATIONSHIP_DAY_HISTORY_KEY]: selectedDate && target ? { target, date: selectedDate } : undefined }, ''); });
  $effect(() => { void (selectedProfileID ?? target); untrack(() => { domainYear = null; details &&= controller.target === target && controller.detail !== null; filenameQuery = ''; mimeFamilies = []; }); });
  const saved = $derived(urlState.relationshipSaved);
  let filterOpen = $state(false);
  const sort = $derived(urlState.relationshipSort);
  let confirmDelete = $state(false);
  $effect(() => { if (confirmDelete) return appShortcuts.pushScope('people-bulk-delete'); });
  const selectedSaved = $derived(directory.rows.filter(person => selection.isSelected(`person:${person.id}`)));
  let bulkPending = $state(false);
  let bulkMessage = $state<string | null>(null);
  let bulkConflict = $state<ValidatedPersonMergeRequired>();
  let bulkIDs = $state<number[]>([]);
  let bulkCompleted = $state(0);
  let bulkContext = $state<ReturnType<RelationshipsController['personMergeContextSnapshot']>>();
  const profileFilters = $derived(Boolean(urlState.directoryContactState || urlState.directoryCategory || urlState.directoryOrganization || urlState.directoryGroup || urlState.directoryPrimaryChannel || urlState.directoryLastContactAfter || urlState.directoryLastContactBefore));
  const archived = $derived(urlState.directoryArchived);
  // Saved people can be filtered to those on a contact list; the other Keep in touch choices are for ranked people.
  const listed = $derived(cadence === 'listed');
  const directoryMode = $derived(facet === 'people' && (saved || listed || archived || profileFilters));
  const rankedList = $derived(facet === 'people' && !directoryMode && sort === 'closest' && query.trim() === '');
  const cadenceBlocked = $derived(Boolean(cadence) && !listed && !rankedList);
  const soloPerson = $derived(urlState.directoryPersonID);
  const predicateKey = $derived(JSON.stringify(page.predicate));
  // The directory outlives this view, so a new mount reloads its retained rows once.
  let appliedRestorationEpoch: number | undefined;
  $effect(() => {
    controller.facet = facet; controller.showAll = showAll; controller.query = query;
    controller.cadence = listed ? '' : cadence; controller.dueWithinDays = urlState.relationshipDueWithinDays;
    controller.sort = sort === 'name' ? { field: 'display_label', direction: 'asc' } : sort === 'last_contact_asc' ? { field: 'latest_at', direction: 'asc' } : sort === 'recent' ? { field: 'latest_at', direction: 'desc' } : { field: 'activity_count', direction: 'desc' };
    void predicateKey;
    if (!directoryMode && !urlState.peopleDuplicates && !cadenceBlocked && !invalidDue) untrack(() => void controller.loadList(page.predicate));
    else untrack(() => controller.suspendList());
  });
  $effect(() => {
    if (!directoryMode || urlState.peopleDuplicates || cadenceBlocked) return;
    const filters = { ...urlState, directoryQuery: query, directorySort: sort === 'last_contact_asc' ? 'last_contact_asc' : sort === 'recent' ? 'last_contact_desc' : 'name' } as const;
    untrack(() => directory.applyURLState(filters, appliedRestorationEpoch !== (appliedRestorationEpoch = restorationEpoch), false));
  });
  // History restoration replaces urlState even when the list scope is unchanged.
  const selectionScope = $derived(JSON.stringify([
    facet, query, sort, directoryMode, predicateKey, showAll, cadence, urlState.relationshipDueWithinDays, invalidDue,
    urlState.directoryContactState, urlState.directoryCategory, urlState.directoryOrganization, urlState.directoryGroup,
    urlState.directoryPrimaryChannel, urlState.directoryLastContactAfter, urlState.directoryLastContactBefore, archived,
  ]));
  $effect(() => { void selectionScope; untrack(() => selection.clear()); });
  $effect(() => { void reviews.lastMerge; untrack(() => void loadGroups()); });
  onMount(() => {
    const observer = new ResizeObserver(([entry]) => narrow = (entry?.contentRect.width ?? 1200) < 720);
    if (root) observer.observe(root);
    return () => { observer.disconnect(); groupsAbort?.abort(); undoFlashes.forEach(dismissFlash); controller.suspendList(); directory.resetForPromotion(); };
  });
  const rows = $derived.by((): PeopleRow[] => cadenceBlocked || invalidDue ? [] : directoryMode ? directory.rows.map((person) => ({
    key: `person:${person.id}`, label: person.display_name || `Person ${person.id}`, detail: person.organizations.join(', '), badge: person.cadence?.frequency_days ? frequencyLabel(person.cadence) : undefined, lastAt: person.last_contact_at ?? '', saved: true, domain: false,
  })) : (controller.listRows as Array<RelationshipRow | PersonSummary | DomainSummary>).map((row) => {
    if ('canonical_id' in row) {
      const person = row as RelationshipRow;
      return { key: `cluster:${person.canonical_id}`, label: person.display_label, detail: `${person.signals.sent_count.toLocaleString()} from you`, lastAt: person.signals.last_interaction_at, saved: Boolean(person.person_id), sharedProfile: person.shared_profile, domain: false, cadence: person.person_id && person.cadence ? cadenceLabel(person.cadence) : undefined, cadenceOverdue: Boolean(person.person_id && person.cadence && !person.cadence.stale && person.cadence.status === 'overdue') };
    }
    if ('domain' in row) {
      const domain = row as DomainSummary;
      return { key: `domain:${domain.domain}`, label: domain.domain, detail: messageCount(domain.activity_count), lastAt: domain.last_at, saved: false, domain: true };
    }
    const person = row as PersonSummary;
    return { key: `cluster:${person.id}`, label: person.display_label, detail: messageCount(person.activity_count), lastAt: person.last_at, saved: Boolean(person.profile), sharedProfile: person.shared_profile, domain: false };
  }));
  const loading = $derived(cadenceBlocked || invalidDue ? false : directoryMode ? directory.loading : controller.listLoading);
  const hasMore = $derived(!cadenceBlocked && !invalidDue && Boolean(directoryMode ? directory.cursor : controller.listCursor));
  const activeKey = $derived(soloPerson !== null ? `person:${soloPerson}` : page.target);
  const hasPerson = $derived(page.target !== null || soloPerson !== null);
  $effect(() => {
    if (narrow && activeKey) void tick().then(() => root?.querySelector<HTMLElement>('.body > .solo-page')?.focus());
  });
  const selectedProfileID = $derived(soloPerson ?? (controller.target === target && controller.detail && 'identifiers' in controller.detail ? (controller.detail as PersonSummary).profile?.id ?? null : null));
  $effect(() => {
    const id = selectedProfileID;
    if (id === null) void target;
    untrack(() => { if (id === null || directory.selectedPersonID !== id) void directory.loadSelection(id); });
  });
  $effect(() => {
    const id = soloPerson, person = directory.detail?.person;
    if (id === null || directory.selectedPersonID !== id || !person) return;
    const targets = person.participant_ids.map((participant) => `cluster:${participant}`);
    const next = targets.includes(page.target ?? '') ? page.target : targets[0] ?? null;
    if (next !== page.target) onReplaceNavigation({ relationshipTarget: next });
  });
  async function open(key: string): Promise<void> {
    onNavigate({ directoryPersonID: key.startsWith('person:') ? Number(key.slice(7)) : null, relationshipTarget: key.startsWith('person:') ? null : key, relationshipFiles: false });
  }
  function escape(event: KeyboardEvent): void {
    const clearsSelection = selection.count > 0 && !(narrow && hasPerson) && !bulkPending && !bulkConflict;
    if (event.key !== 'Escape' || !(hasPerson || clearsSelection) || urlState.peopleDuplicates || appShortcuts.activeScope() !== ROOT_SCOPE) return;
    if ((event.target as Element | null)?.closest('input, textarea, select, [contenteditable]') || document.querySelector('.kit-popover-card')) return;
    if (clearsSelection) {
      selection.clear();
      void tick().then(() => { if (document.activeElement === document.body) focusList(); });
    } else close();
    event.preventDefault();
    event.stopPropagation();
  }
  function close(): void {
    onNavigate({ directoryPersonID: null, relationshipTarget: null, relationshipFiles: false });
    void tick().then(focusList);
  }
  function focusList(): void { root?.querySelector<HTMLElement>('[aria-label="People results"]')?.focus(); }
  function reset(): void { onNavigate(clearedPeopleFilters); }
  const filterSections = $derived<FilterDropdownSection[]>([{ items: [
    { id: 'duplicates', active: false, label: 'Possible duplicates', onSelect: () => onNavigate({ peopleDuplicates: true, identityState: 'candidate' }) },
    { id: 'saved', label: 'Saved', active: saved, closeOnSelect: false, onSelect: () => onNavigate({ relationshipSaved: !saved }) },
    // Group counts leave archived people out, so the archived view has no group or contact-list choice.
    ...(facet === 'people' ? [{ id: 'archived', label: 'Archived people', active: archived, onSelect: () => onNavigate(archived ? { directoryArchived: false } : { directoryArchived: true, directoryGroup: null, relationshipCadence: '', relationshipDueWithinDays: null }) }] : []),
    ...(rankedList ? [{ id: 'one-way', label: 'Include one-way senders', active: showAll, closeOnSelect: false, onSelect: () => onShowAllChange(!showAll) }] : []),
    { id: 'profile', label: 'Profile filters', active: profileFilters, onSelect: () => filterOpen = !filterOpen },
  ] }, ...(facet === 'people' ? [{ title: 'Keep in touch', items: cadenceOptions.map(option => ({
    id: `cadence-${option.value}`, label: option.label, active: cadence === option.value,
    onSelect: () => onNavigate({ relationshipCadence: cadence === option.value ? '' : option.value, relationshipDueWithinDays: null }),
  })) }] : [])]);
  // Null until they load, and again when they can't: counts from before a failed reload are out of date.
  let groups = $state<PersonGroup[] | null>(null);
  let groupsFailed = $state(false);
  let groupsAbort: AbortController | undefined;
  async function loadGroups(): Promise<void> {
    groupsAbort?.abort();
    const abort = groupsAbort = new AbortController();
    let next: PersonGroup[] | undefined;
    try { next = (await listPersonGroups({ ...page.client, signal: abort.signal })).data?.groups; }
    catch { /* The list says so. */ }
    if (abort.signal.aborted) return;
    groups = next ?? null;
    groupsFailed = !next;
  }
  // The URL holds the group's ID; its choice or chip says the name.
  const groupID = $derived(urlState.directoryGroup);
  const group = $derived(groups?.find(other => other.id === groupID));
  const choices = $derived(facet === 'people' && !archived ? [
    { value: 'all', name: 'All' }, { value: 'listed', name: 'On a contact list' },
    ...(groups ?? []).map(({ id, name, member_count }) => ({ value: String(id), name, count: member_count })),
  ] : []);
  // Nothing is pressed over ranked people, or while a Keep in touch choice hides the list.
  const choice = $derived(!directoryMode || archived || cadenceBlocked ? '' : listed ? 'listed' : groupID ? String(groupID) : 'all');
  const pressedGroup = $derived(group && choice === String(group.id) ? group : undefined);
  function choose(value: string): void {
    onNavigate({ relationshipSaved: true, directoryGroup: value === 'all' || value === 'listed' ? null : Number(value), relationshipCadence: value === 'listed' ? 'listed' : '', relationshipDueWithinDays: null });
  }
  // A pressed choice already says its filter, so no removable chip repeats it.
  const chips = $derived([
    ...(cadence && choice !== 'listed' && (facet === 'people' || cadenceBlocked) ? [{ id: 'cadence', label: listed ? 'On a contact list' : `Keep in touch: ${cadenceOptions.find(option => option.value === cadence)?.label}`, onremove: clearCadence }] : []),
    ...(facet === 'people' ? [
      ...(saved ? [{ id: 'saved', label: 'Saved', onremove: () => onNavigate({ relationshipSaved: false }) }] : []),
      ...(showAll && rankedList ? [{ id: 'one-way', label: 'Including one-way senders', onremove: () => onShowAllChange(false) }] : []),
      ...(['directoryContactState', 'directoryCategory', 'directoryOrganization', 'directoryPrimaryChannel', 'directoryLastContactAfter', 'directoryLastContactBefore'] as const)
        .filter((key) => urlState[key]).map((key) => ({ id: key, label: key === 'directoryContactState' ? contactStateLabel(urlState[key]) : key === 'directoryPrimaryChannel' ? channelLabel(urlState[key]) : key === 'directoryLastContactAfter' ? `Last contacted after ${formatDay(urlState[key])}` : key === 'directoryLastContactBefore' ? `Last contacted before ${formatDay(urlState[key])}` : urlState[key], onremove: () => onNavigate({ [key]: '' }) })),
      ...(archived ? [{ id: 'archived', label: 'Archived people', onremove: () => onNavigate({ directoryArchived: false }) }] : []),
      ...(groupID && !pressedGroup ? [{ id: 'directoryGroup', label: group?.name ?? (groups ? 'Deleted group' : 'Group'), onremove: () => onNavigate({ directoryGroup: null }) }] : []),
    ] : []),
  ]);
  function loadMore(): void { if (directoryMode) void directory.loadNextPage(); else void controller.loadMoreList(); }
  async function deleteSelected(): Promise<void> {
    if (bulkPending || selectedSaved.length === 0) return;
    bulkMessage = null;
    await queueBulk(async () => {
      const deleted: number[] = [], failures: string[] = [];
      for (const profile of selectedSaved) {
        const id = profile.id;
        try {
          const result = await deletePerson({ id }, { ...page.client, headers: { 'If-Match': `"person-${id}-r${profile.revision}"` } });
          if (result.response.status === 204) { deleted.push(id); selection.explicitKeys.delete(`person:${id}`); }
          else failures.push(`${profile.display_name || `Person ${id}`}: ${result.error?.message ?? 'Could not delete.'}`);
        } catch (cause) { failures.push(`${profile.display_name || `Person ${id}`}: ${cause instanceof Error ? cause.message : 'Could not delete.'}`); }
      }
      await directory.removeDeletedPeople(deleted);
      await peopleDeleted(deleted);
      bulkMessage = `${deleted.length} deleted.${failures.length ? ` ${failures.join(' ')}` : ''}`;
      confirmDelete = false;
    });
  }
  async function peopleDeleted(ids: number[]): Promise<void> {
    onDuplicatesChanged();
    void loadGroups();
    if (selectedProfileID !== null && ids.includes(selectedProfileID)) close();
  }
  interface BulkResult {
    message?: string;
    failed?: boolean;
    /** Selected people the action is finished with. */
    done?: number[];
    /** People the list may now show differently. */
    changed: number[];
    undo?: () => Promise<BulkResult>;
  }
  let bulkQueue = Promise.resolve();
  const undoFlashes: number[] = [];
  // An Undo pressed while another write runs waits for it.
  function queueBulk(write: () => Promise<void>): Promise<void> {
    const result = bulkQueue.then(async () => {
      bulkPending = true;
      try { await write(); }
      finally { bulkPending = false; }
    });
    bulkQueue = result.catch(() => {});
    return result;
  }
  function runBulk(write: () => Promise<BulkResult>): void {
    void queueBulk(async () => {
      const { message, failed, done = [], changed, undo } = await write();
      for (const id of done) selection.explicitKeys.delete(`person:${id}`);
      await directory.reconcilePeople(changed);
      for (const key of selection.explicitKeys) {
        if (key.startsWith('person:') && !directory.rows.some(person => key === `person:${person.id}`)) selection.explicitKeys.delete(key);
      }
      if (message) undoFlashes.push(showFlash(message, { durationMs: 10000, tone: failed ? 'danger' : 'neutral', action: undo ? { label: 'Undo', onclick: () => runBulk(undo) } : undefined }));
    }).then(async () => {
      await tick();
      if (document.activeElement === document.body) focusList();
    });
  }
  const peopleCount = (count: number): string => `${count.toLocaleString()} ${count === 1 ? 'person' : 'people'}`;

  function keepInTouch(days: number | null): void {
    const chosen = selectedSaved.map(person => ({ id: person.id, days: person.cadence?.frequency_days ?? null }));
    const changes = chosen.filter(person => person.days !== days).map(({ id }) => ({ id, days }));
    const skipped = chosen.filter(person => person.days === days).map(person => person.id);
    bulkMessage = null;
    runBulk(async () => {
      const { undo, already, error } = await writeContactLists(page.client, changes);
      const who = error ? `${undo.length} of ${peopleCount(changes.length - already.length)}` : peopleCount(undo.length);
      const did = days === null ? `Stopped for ${who}` : `${who} set to ${CONTACT_LISTS.find(list => list.days === days)!.label.toLowerCase()}`;
      const count = skipped.length + already.length;
      const unchanged = count ? ` (${count} already ${count === 1 ? 'was' : 'were'})` : '';
      async function restore(remaining: typeof undo): Promise<BulkResult> {
        const back = await writeContactLists(page.client, remaining);
        const changed = remaining.map(change => change.id);
        if (!back.error) return { changed };
        const completed = back.undo.length + back.already.length;
        const [first, ...rest] = remaining.slice(completed);
        return {
          changed, failed: true,
          message: `${completed} of ${peopleCount(remaining.length)} changed back. ${back.error}`,
          undo: () => restore([...rest, first!]),
        };
      }
      return {
        message: error ? `${did}${unchanged}. ${error}` : `${undo.length ? did : 'Nothing changed'}${unchanged}`,
        failed: Boolean(error),
        done: [...skipped, ...already, ...undo.map(change => change.id)],
        changed: chosen.map(person => person.id),
        undo: undo.length ? () => restore(undo) : undefined,
      };
    });
  }

  /** One request that moves people, answering with who moved. */
  type Move = (ids: number[]) => Promise<{ moved?: number[]; error?: unknown }>;
  const groupMove = (groupId: number, add: boolean): Move => async ids => {
    if (add) {
      const { data, error } = await addPersonGroupMembers({ groupId }, { person_ids: ids }, page.client);
      return { moved: data?.added_person_ids, error };
    }
    const { data, error } = await removePersonGroupMembers({ groupId }, { person_ids: ids }, page.client);
    return { moved: data?.removed_person_ids, error };
  };
  const archiveMove = (to: boolean): Move => async ids => {
    const { data, error } = await setPeopleArchive({ archived: to, person_ids: ids }, page.client);
    return { moved: data?.changed_person_ids, error };
  };
  async function attempt(move: Move, ids: number[], fallback: string): Promise<{ moved?: number[]; refused?: string }> {
    try {
      const { moved, error } = await move(ids);
      return moved ? { moved } : { refused: errorMessage(error, fallback) };
    } catch (cause) { return { refused: errorMessage(cause, fallback) }; }
    finally { await loadGroups(); }
  }
  /** Moves the selected people; Undo moves back only those who moved. */
  function moveSelected(move: Move, back: Move, fallback: string, describe: (names: string[]) => string): void {
    const chosen = selectedSaved;
    const ids = chosen.map(person => person.id);
    bulkMessage = null;
    runBulk(async () => {
      const { moved, refused } = await attempt(move, ids, fallback);
      if (!moved) return { message: refused, failed: true, changed: ids };
      const restore = async (): Promise<BulkResult> => {
        const undone = await attempt(back, moved, "Couldn't undo.");
        return { changed: moved, failed: !undone.moved, message: undone.refused, undo: undone.moved ? undefined : restore };
      };
      return {
        message: describe(chosen.filter(person => moved.includes(person.id)).map(person => person.display_name || `Person ${person.id}`)),
        done: ids,
        changed: ids,
        undo: moved.length ? restore : undefined,
      };
    });
  }
  function listNames(names: string[]): string {
    const others = names.length - 2;
    return new Intl.ListFormat('en-US').format(others > 0 ? [...names.slice(0, 2), `${others} ${others === 1 ? 'other' : 'others'}`] : names);
  }
  function addToGroup({ id, name }: PersonGroup): void {
    moveSelected(groupMove(id, true), groupMove(id, false), `Couldn't add to ${name}.`, names => names.length ? `Added ${listNames(names)} to ${name}` : `Already in ${name}`);
  }
  function removeFromGroup({ id, name }: PersonGroup): void {
    moveSelected(groupMove(id, false), groupMove(id, true), `Couldn't remove from ${name}.`, names => names.length ? `Removed ${listNames(names)} from ${name}` : `Nobody was in ${name}`);
  }
  function toggleArchived(): void {
    const to = !archived;
    moveSelected(archiveMove(to), archiveMove(!to), to ? "Couldn't archive." : "Couldn't unarchive.", names => names.length ? `${to ? 'Archived' : 'Unarchived'} ${peopleCount(names.length)}` : 'Nothing changed');
  }
  async function startBulk(): Promise<void> {
    const ids = [...selection.explicitKeys].map((key) => /^cluster:([1-9][0-9]*)$/.exec(key)?.[1]).filter((id): id is string => id !== undefined).map(Number);
    if (ids.length < 2 || bulkPending || bulkConflict) return;
    bulkMessage = null;
    const context = controller.personMergeContextSnapshot();
    await queueBulk(async () => {
      bulkIDs = ids; bulkCompleted = 0; bulkContext = context;
      await continueBulk();
    });
  }
  async function continueBulk(): Promise<void> {
    if (bulkIDs.length < 2) return;
    const { controller } = page;
    try {
      while (bulkCompleted < bulkIDs.length - 1) {
        const next = bulkIDs[bulkCompleted + 1]!;
        const result = await controller.linkParticipants(bulkIDs[0]!, next);
        if (result.ok || result.code === 'already_linked') {
          if (result.ok) { onDuplicatesChanged(); await directory.refreshSelectedPerson(); }
          bulkCompleted += 1; continue;
        }
        if (result.code === 'merge_required') { bulkConflict = result.conflict; return; }
        bulkMessage = `${bulkCompleted} of ${bulkIDs.length - 1} linked. ${result.message}`; return;
      }
      selection.clear();
      bulkMessage = 'People are now treated as the same person.';
    } finally {
      // Linking moves activity between people, even when navigation has unmounted this workspace.
      if (bulkCompleted > 0) await directory.reloadFirstPage();
    }
  }
  async function refreshProfiles(): Promise<void> {
    onDuplicatesChanged();
    void loadGroups();
    await directory.reloadFirstPage();
    if (directory.selectedPersonID === selectedProfileID) await directory.refreshSelectedPerson();
  }
  async function reconcilePersonMerge(context: RelationshipsMergeContext, success: PersonMergeSuccess | undefined = undefined): Promise<void> {
    if (success && soloPerson === success.result.merge.absorbed_person_id) {
      onReplaceNavigation({ directoryPersonID: success.survivor.id });
    }
    await Promise.all([controller.reconcilePersonMerge(context), refreshProfiles()]);
  }
  async function merged(success: PersonMergeSuccess): Promise<void> {
    await queueBulk(async () => {
      controller.recordIdentityCacheState(success.result.identity_revision, success.result.cache_state);
      bulkConflict = undefined;
      if (soloPerson === success.result.merge.absorbed_person_id) onReplaceNavigation({ directoryPersonID: success.survivor.id });
      page.onAnnounce?.(`Profiles merged into ${success.survivor.display_name}.`);
      if (bulkContext) await reconcilePersonMerge(bulkContext);
      await continueBulk();
    });
  }
</script>

{#snippet cadenceControls()}
  {#if cadence === 'due'}
    <div class="cadence-controls">
      <label>Due within days<span class="due-value"><NumberInput block ariaLabel="Due within days" value={dueDraft} min={0} max={DUE_WITHIN_MAX} step={1} invalid={invalidDue} oninput={changeDue} /></span></label>
      <span>Includes overdue. Uses UTC days; empty means today (0).</span>
      {#if invalidDue}<span class="cadence-error" role="alert">Enter a whole number from 0 to {DUE_WITHIN_MAX} to show results.</span>{/if}
    </div>
  {/if}
  {#if cadenceBlocked}
    <div class="cadence-explanation">
      <p role="status">Keep-in-touch filters require People sorted by Closest, without search, Saved, or profile filters.</p>
    </div>
  {/if}
{/snippet}
{#snippet bulkActions()}
  {#if directory.pageRecovery !== 'reload' && !directory.error}
    <PeopleBulkActions {groups} {groupsFailed} group={pressedGroup} {archived} onKeepInTouch={keepInTouch} onAddToGroup={addToGroup} onRemoveFromGroup={removeFromGroup} onArchive={toggleArchived} />
  {/if}
{/snippet}
{#snippet list()}
  <div class="list">
    {#if filterOpen && facet === 'people'}
      <div class="filters" role="group" aria-label="Profile filters">
        <SelectDropdown title="Contact state" value={urlState.directoryContactState} options={[{ value: '', label: 'Any status' }, { value: 'active', label: 'Active' }, { value: 'inactive', label: 'Inactive' }]} onchange={(value) => onNavigate({ directoryContactState: value })} />
        <TextInput ariaLabel="Category filter" placeholder="Category" value={urlState.directoryCategory} oninput={(value) => onDraftNavigation({ directoryCategory: value })} />
        <TextInput ariaLabel="Organization filter" placeholder="Organization" value={urlState.directoryOrganization} oninput={(value) => onDraftNavigation({ directoryOrganization: value })} />
        <SelectDropdown title="Primary channel" value={urlState.directoryPrimaryChannel} options={[{ value: '', label: 'All channels' }, ...PRIMARY_CHANNELS.map((value) => ({ value, label: channelLabel(value) }))]} onchange={(value) => onNavigate({ directoryPrimaryChannel: value })} />
        <label>Last contacted after
          <!-- kit-ui-check-ignore: retain the existing Directory optional one-sided date control. -->
          <input type="date" value={urlState.directoryLastContactAfter} onchange={(event) => onNavigate({ directoryLastContactAfter: event.currentTarget.value })} /></label>
        <label>Last contacted before
          <!-- kit-ui-check-ignore: retain the existing Directory optional one-sided date control. -->
          <input type="date" value={urlState.directoryLastContactBefore} onchange={(event) => onNavigate({ directoryLastContactBefore: event.currentTarget.value })} /></label>
      </div>
    {/if}
    <div inert={bulkPending || Boolean(bulkConflict)} class="list-content">
      <PeopleList blocked={cadenceBlocked || invalidDue} {cadenceControls} pageRecovery={directoryMode ? directory.pageRecovery : controller.listError && !controller.listCursor ? 'reload' : null} {rows} {loading} loadingMore={directoryMode ? directory.loadingMore : controller.listLoadingMore} {hasMore}
        countLabel={`${(directoryMode ? rows.length : controller.listTotalCount ?? rows.length).toLocaleString()}${hasMore && directoryMode ? '+' : ''} ${facet === 'domains' ? (rows.length === 1 && !hasMore ? 'domain' : 'domains') : (rows.length === 1 && !hasMore ? 'person' : 'people')}`}
        error={cadenceBlocked || invalidDue ? null : directoryMode ? directory.error ?? directory.pageError : controller.listError} degraded={cadenceBlocked || invalidDue || directoryMode ? null : controller.degraded}
        {facet} savedOnly={saved} {query} {activeKey} {selection} {filterSections} filterCount={chips.length + (choice === 'listed' || pressedGroup ? 1 : 0)} onResetFilters={reset} {chips} {choices} {choice} onChoose={choose} choicesError={groupsFailed && choices.length ? "Couldn't load groups." : ''} {bulkActions} sort={directoryMode && sort === 'closest' ? 'name' : sort}
        sortOptions={[...(!directoryMode ? [{ value: 'closest', label: 'Closest' }] : []), { value: 'recent', label: 'Most recent' }, { value: 'name', label: 'Name' }, ...(directoryMode || sort === 'last_contact_asc' ? [{ value: 'last_contact_asc', label: 'Least recently contacted' }] : [])]}
        canDelete={!directory.loading && selectedSaved.length > 0 && [...selection.explicitKeys].every(key => key.startsWith('person:'))} onDelete={() => confirmDelete = true}
        canMerge={selection.count >= 2 && [...selection.explicitKeys].every((key) => key.startsWith('cluster:'))}
        onFacetChange={(value) => onNavigate({ relationshipFacet: value, directoryPersonID: null, relationshipTarget: null, relationshipFiles: false })} onSortChange={(value) => onNavigate({ relationshipSort: value as ExploreURLState['relationshipSort'] })} onOpen={(key) => void open(key)}
        buildingCache={controller.buildingCache} onBuildCache={() => void controller.buildPeopleList()}
        onLoadMore={loadMore} onRetry={() => directoryMode ? void directory.reloadFirstPage() : controller.degraded ? void controller.buildPeopleList() : void controller.loadList(page.predicate)} onMerge={() => void startBulk()} />
    </div>
    {#if bulkMessage}<p role="status">{bulkMessage}</p>{/if}
  </div>
{/snippet}
{#snippet person()}
  {#if soloPerson !== null && directory.selectedPersonID !== soloPerson}
    <section class="solo"><p role="status">Loading person…</p><Button label="Back to People" onclick={close} /></section>
  {:else}
  <PersonPage {...page} {directory} bind:details bind:selectedDate bind:domainYear bind:sort={fileSort} bind:filenameQuery bind:mimeFamilies
    onRecordDeleted={(deletedID) => void peopleDeleted([deletedID])}
    onSplitCommitted={async (context) => { onDuplicatesChanged(); void loadGroups(); onReplaceNavigation({ directoryPersonID: context.sourcePersonID }); await directory.reconcilePersonSplit(context); await controller.reconcilePersonMerge(controller.personMergeContextSnapshot()); }}
    onReconcilePersonMerge={(context, participantsLinked, success) => participantsLinked ? refreshProfiles() : reconcilePersonMerge(context, success)}
    onIdentityChange={() => { onDuplicatesChanged(); return directory.reloadFirstPage(); }} durablePersonID={soloPerson} onBack={narrow ? close : undefined} />
  {/if}
{/snippet}
<!-- svelte-ignore a11y_no_noninteractive_element_interactions -- Escape returns from a person to the list. -->
<main class="people" aria-label="People" bind:this={root} onkeydown={escape}>
  <div class="heading"><PageHeader title={urlState.peopleDuplicates ? 'Possible duplicates' : 'People'}>{#snippet actions()}{#if urlState.peopleDuplicates}<Button label="Back to People" onclick={() => onNavigate({ peopleDuplicates: false })} />{/if}{/snippet}</PageHeader></div>
  {#if urlState.peopleDuplicates}
    <PossibleDuplicates controller={reviews} onDecide={(candidate, decision) => reviews.queueDecision(candidate, decision)} />
  {:else}
  <div class="body">
    {#if narrow}{#if hasPerson}<div class="solo-page" tabindex="-1">{@render person()}</div>{:else}{@render list()}{/if}
    {:else}<SplitPane ariaLabel="Resize people list" storageKey="msgvault.people.list-pane.size" initialSize={380} minPrimary={300} maxPrimary={480}>
      {#snippet primary()}{@render list()}{/snippet}{#snippet secondary()}{@render person()}{/snippet}
    </SplitPane>{/if}
  </div>
  {/if}
  {#if bulkConflict}<PersonBindingConflictModal client={page.client} conflict={bulkConflict} onOpenProfile={(id) => page.onOpenDirectoryPerson?.(id)} onSuccess={merged} onClose={() => { bulkConflict = undefined; bulkMessage = `${bulkCompleted} of ${bulkIDs.length - 1} linked. Linking stopped.`; }} />{/if}
  <ConfirmDialog
    open={confirmDelete}
    title="Delete people"
    message={`This permanently deletes ${selectedSaved.length} saved profiles, their contact points, and profile history. Archived messages stay.`}
    confirmLabel="Confirm delete"
    busyLabel="Deleting…"
    busy={bulkPending}
    onconfirm={() => void deleteSelected()}
    oncancel={() => (confirmDelete = false)}
  />
</main>
<style>
  .people { display: flex; min-height: 0; height: 100%; flex-direction: column; background: var(--bg-canvas); }
  .heading { --page-header-gap: 0px; padding: var(--space-5) var(--page-gutter) var(--field-gap); }
  .body { display: flex; min-height: 0; flex: 1; }
  .list { display: flex; min-height: 0; height: 100%; width: 100%; flex-direction: column; }
  .list-content { display: flex; min-height: 0; flex: 1; }
  .filters { display: flex; flex-wrap: wrap; gap: var(--control-gap); padding: var(--space-3); }
  .cadence-controls { display: flex; flex-direction: column; gap: var(--space-2); color: var(--text-muted); font-size: var(--font-size-xs); }
  .cadence-controls label { display: flex; align-items: center; gap: var(--space-3); }
  .due-value { width: 8ch; }
  .cadence-error { color: var(--status-error-ink); }
  .cadence-explanation { display: flex; flex-direction: column; align-items: flex-start; gap: var(--space-2); color: var(--text-muted); font-size: var(--font-size-xs); }
  .cadence-explanation p { margin: 0; }
  .filters label { display: flex; flex-direction: column; color: var(--text-secondary); font-size: var(--font-size-sm); }
  .solo-page { height: 100%; min-width: 0; display: flex; flex-direction: column; min-height: 0; flex: 1; }
  .solo { padding: var(--page-gutter); }
</style>
