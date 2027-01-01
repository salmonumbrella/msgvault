<script lang="ts" module>
  // The last archive write answered. Leaving a person replaces the page that asked, so the page now there learns of it here.
  let answered = $state.raw<{ personID: number; archived?: boolean; refusal?: string } | null>(null);
</script>

<script lang="ts">
  import { untrack } from 'svelte';
  import { MediaQuery } from 'svelte/reactivity';
  import { contactRoutes } from '../../people/contact-links';
  import PersonQuickActions from './PersonQuickActions.svelte';
  import { getPersonArchive, setPersonArchive } from '../../api/generated/api/api';
  import { Button, EmptyState, MEDIA, overlayScrollbars, SegmentedControl } from '@kenn-io/kit-ui';
  import EmptyLine from '../common/EmptyLine.svelte';
  import type { APIClient } from '../../api/client';
  import type { DirectoryController } from '../../directory/controller.svelte';
  import type { DirectoryProfileConflict } from '../../directory/models';
  import type { DirectoryProfileController } from '../../directory/profile-controller.svelte';
  import PersonDetails from './PersonDetails.svelte';
  import PersonRecordActions from '../directory/PersonRecordActions.svelte';
  import type { PersonMergeSuccess } from '../../directory/person-merge';
  import type { MessagesTable } from '../../explore/loader.svelte';
  import type { MeetingRef } from '../../api/generated/models';
  import { contextPredicate, type RelationshipsController, type RelationshipsMergeContext } from '../../relationships/controller.svelte';
  import type { DomainSummary, PersonSummary, ExplorePredicate, FileSearchSort, FileMIMEFamily, PersonFileDirection, ExploreFilter } from '../../explore/models';
  import PersonAddresses from './PersonAddresses.svelte';
  import { formatContactDate } from '../../directory/labels';
  import MergePeopleDialog from './MergePeopleDialog.svelte';
  import RelationshipCalendar from '../relationships/RelationshipCalendar.svelte';
  import { localDayBoundsUTC } from '../relationships/timeline-support';
  import { RELATIONSHIP_READER_HISTORY_KEY, relationshipReaderHistory } from '../../relationships/reader-history';
  import FilesWorkspace from '../files/FilesWorkspace.svelte';
  import PersonHeader from './PersonHeader.svelte';
  import { displayClaimValue } from '../directory/attribute-value';
  import InlineNotice from '../common/InlineNotice.svelte';
  import PersonMessages from './PersonMessages.svelte';
  import DomainCalendar from './DomainCalendar.svelte';

  let { client, directory, onRecordDeleted, onSplitCommitted, onOpenCardDAVConflict, onOpenCardDAVSettings, controller, target, filesOpen, predicate, onFilesToggle, onBack, durablePersonID = null,
    onConfigureVisualSearch, onOpenDirectoryPerson, onAnnounce, onOpenPerson, onOpenMeeting, onOpenSettings, sweepConfigured,
    onOpenFileItem, onOpenFileConversation, onReconcilePersonMerge, onIdentityChange, onArchiveChange, personFilePresentation = 'files', personFileDirections = ['from_person'],
    onPersonFilePresentationChange, onPersonFileDirectionsChange, onFiltersChange, onMessagesTableChange,
    details = $bindable(false), selectedDate = $bindable<string | null>(null), domainYear = $bindable<number | null>(null),
    sort = $bindable<FileSearchSort>({ field: 'occurred_at', direction: 'desc' }), filenameQuery = $bindable(''), mimeFamilies = $bindable<FileMIMEFamily[]>([]) }:
    { client: APIClient; directory: DirectoryController; onRecordDeleted?: (personID: number) => void; onSplitCommitted?: (context: import('../../directory/person-merge-history-controller.svelte').PersonSplitCommittedContext) => void | Promise<void>; onOpenCardDAVConflict?: (id: number) => void; onOpenCardDAVSettings?: () => void; controller: RelationshipsController; target: string | null; filesOpen: boolean; predicate: ExplorePredicate; durablePersonID?: number | null;
      onReconcilePersonMerge: (context: RelationshipsMergeContext, participantsLinked?: boolean, success?: PersonMergeSuccess) => Promise<void>; onIdentityChange?: () => Promise<void>; onArchiveChange?: (personID: number) => Promise<void>;
      onFilesToggle: (value: boolean) => void; onBack?: () => void;
      onOpenDirectoryPerson?: (id: number) => void; onAnnounce?: (message: string) => void; onOpenPerson?: (id: number) => void;
      sweepConfigured?: boolean; onConfigureVisualSearch?: () => void; onOpenMeeting?: (meeting: MeetingRef) => void; onOpenSettings?: (category?: string) => void; onOpenFileItem?: (key: string) => void;
      onOpenFileConversation?: (key: string, messageID: number, conversationID: number) => void;
      personFilePresentation?: 'media' | 'files'; personFileDirections?: PersonFileDirection[];
      details?: boolean; selectedDate?: string | null; domainYear?: number | null; sort?: FileSearchSort; filenameQuery?: string; mimeFamilies?: FileMIMEFamily[];
      onFiltersChange: (filters: ExploreFilter[]) => void;
      onMessagesTableChange?: (table: MessagesTable | undefined) => void;
      onPersonFilePresentationChange?: (value: 'media' | 'files') => void; onPersonFileDirectionsChange?: (value: PersonFileDirection[]) => void } = $props();
  const touch = new MediaQuery(MEDIA.touch);
  const context = $derived(contextPredicate(predicate));
  const domain = $derived(target?.startsWith('domain:') ? target.slice(7) : undefined);
  const detail = $derived(controller.target === target ? controller.detail : null);
  const person = $derived(detail && !domain ? detail as PersonSummary : null);
  const scope = $derived(domain ? { kind: 'domain' as const, domain } : controller.target === target && controller.canonicalID !== null ? { kind: 'person' as const, id: controller.canonicalID } : undefined);
  const profileID = $derived(durablePersonID ?? person?.profile?.id ?? null);
  const savedProfile = $derived(directory.selectedPersonID === profileID ? directory.profile : null);
  const savedEntity = $derived(profileID !== null && directory.selectedPersonID === profileID ? directory.entity : null);
  $effect(() => {
    void savedProfile;
    // Stop following loading state once this profile's unfiltered metadata is available.
    if (untrack(() => !directory.detail)) void directory.detailLoading;
    if (untrack(() => target === null || controller.target !== target || controller.timelineLoading)) void controller.timelineLoading;
    untrack(() => {
      if (directory.detailLoading || directory.selectedPersonID !== profileID || !directory.detail) return;
      if (target === null ? directory.detail.person?.participant_ids.length : controller.target !== target || controller.timelineLoading) return;
      details ||= !filesOpen &&
        !(controller.target === target && target !== null && controller.firstContactAt);
      // Decide the initial tab first so Details and the header never both start the read.
      if (!details) void savedEntity?.loadEmploymentProjection();
    });
  });
  const role = $derived.by(() => {
    const job = savedEntity?.employmentProjection;
    return job ? displayClaimValue({ title: job.title, role: job.role, organization: job.organization_name }, 'employment') : null;
  });
  // Each records the saved profile it is about, so it never shows on the next person opened.
  let archive = $state.raw<{ owner: DirectoryProfileController; archived: boolean } | null>(null);
  let archiveFailure = $state.raw<{ owner: DirectoryProfileController; message: string; retry?: () => void } | null>(null);
  let archiveRead: AbortController | undefined;
  const archived = $derived(archive && archive.owner === savedProfile ? archive.archived : undefined);
  async function readArchive(owner: DirectoryProfileController, id: number): Promise<void> {
    archiveRead?.abort();
    const abort = archiveRead = new AbortController();
    // Reading again answers an earlier read's failure, not a change's refusal. Another person's failure goes too.
    if (archiveFailure?.retry || archiveFailure?.owner !== owner) archiveFailure = null;
    const response = await getPersonArchive({ id }, { ...client, signal: abort.signal }).catch(() => undefined);
    if (abort.signal.aborted) return;
    if (response?.data) archive = { owner, archived: response.data.archived };
    else archiveFailure ??= { owner, message: "Couldn't check whether this person is archived.", retry: () => void readArchive(owner, id) };
  }
  $effect(() => {
    const owner = savedProfile, id = profileID, answer = answered;
    // A merge or a split reloads the person, who may now be archived.
    void owner?.person;
    if (owner && id !== null) untrack(() => {
      void readArchive(owner, id);
      if (answer?.personID !== id) return;
      // Applied and said once. The state the write answered stands if reading it again fails.
      if (answer.archived !== undefined) archive = { owner, archived: answer.archived };
      if (answer.refusal) archiveFailure = { owner, message: answer.refusal };
      answer.archived = answer.refusal = undefined;
    });
  });
  async function setArchived(id: number, value: boolean): Promise<void> {
    archiveFailure = null;
    const response = await setPersonArchive({ id }, { archived: value }, client).catch(() => undefined);
    if (response?.data) void onArchiveChange?.(id);
    const refusal = response?.error?.error === 'person_profile_not_found' ? 'This person no longer exists' : `Couldn't ${value ? 'archive' : 'unarchive'} this person.`;
    answered = { personID: id, archived: response?.data?.archived, refusal: response?.data ? undefined : refusal };
  }
  const routes = $derived(contactRoutes(savedProfile?.structuredProfile?.contact_points, person?.identifiers));
  const name = $derived(domain ?? savedProfile?.person?.display_name ?? person?.display_label ?? 'Person');
  let page = $state<HTMLElement>();
  let headerConflict = $state.raw<DirectoryProfileConflict>();
  let saving = $state(false);
  let mergeOpen = $state(false);
  $effect(() => { void target; mergeOpen = false; });
  async function savePerson(): Promise<void> {
    if (!person || saving) return;
    saving = true;
    try { const result = await directory.promote(person.id); if (result.ok) await controller.reconcilePersonMerge(controller.personMergeContextSnapshot()); } finally { saving = false; }
  }
  const email = $derived(person?.identifiers?.find((identity) => identity.type === 'email')?.value ?? '');
  const since = $derived(controller.firstContactAt ? new Intl.DateTimeFormat('en-US', { month: 'short', year: 'numeric' }).format(new Date(controller.firstContactAt)) : undefined);
  const period = $derived.by(() => {
    if (!selectedDate) return null;
    const bounds = localDayBoundsUTC(`${selectedDate}T00:00:00`);
    return { after: bounds.start, before: bounds.end };
  });
  $effect(() => {
    if (!selectedDate || !detail) return;
    const year = Number(selectedDate.slice(0, 4));
    if (domain) domainYear = year;
    else if (controller.relationshipCalendarYear !== year) void controller.loadRelationshipYear(year);
  });
  // Files pushes its own entry first, so this drops the cleared day only from that entry's reader.
  function clearDate(): void {
    selectedDate = null;
    const reader = relationshipReaderHistory(window.history.state, 'relationships', target);
    if (reader) window.history.replaceState({ ...window.history.state, [RELATIONSHIP_READER_HISTORY_KEY]: { ...reader, bounds: undefined } }, '');
  }
  $effect(() => { if (filesOpen) clearDate(); });
  // Linking or unlinking moves a person's activity, so the open profile and the caller's saved list refresh too.
  async function refreshSaved<T extends { ok: boolean }>(outcome: T): Promise<T> {
    if (outcome.ok) await Promise.all([savedProfile ? directory.refreshSelectedPerson() : undefined, onIdentityChange?.()]);
    return outcome;
  }
</script>

{#snippet files()}
  <div class="files"><FilesWorkspace {onConfigureVisualSearch} onOpenTaskSettings={() => onOpenSettings?.()} {client} embedded showHeader={false} predicate={context} identityScope={profileID === null ? scope : { kind: 'durable-person', id: profileID }} {sort} {filenameQuery} {mimeFamilies}
    personPresentation={personFilePresentation} personDirections={personFileDirections} onSortChange={(value) => sort = value}
    onFilenameQueryChange={(value) => filenameQuery = value} onMIMEFamiliesChange={(value) => mimeFamilies = value}
    onPersonPresentationChange={onPersonFilePresentationChange} onPersonDirectionsChange={onPersonFileDirectionsChange}
    onOpenItem={onOpenFileItem} onOpenConversation={onOpenFileConversation} /></div>
{/snippet}

<section bind:this={page} class="person-page" role="group" aria-label="Person page" {@attach overlayScrollbars()}>
  {#if durablePersonID !== null || (detail && !controller.detailMissing)}
    <PersonHeader {client} {name} {email} domain={Boolean(domain)} profile={profileID === null ? null : savedProfile} {role} {archived} bind:reported={headerConflict} {onBack} {onAnnounce} onOpenDetails={() => details = true}>
      {#snippet actions()}
        {#if !domain}<Button label="Merge with…" onclick={() => mergeOpen = true} />{/if}
        {#if profileID !== null && savedProfile}{#key savedProfile}<PersonRecordActions {client} controller={savedProfile} personID={profileID} {name} identifiers={person?.identifiers} {role} {archived} onSetArchived={value => void setArchived(profileID, value)} onOpenPerson={onOpenDirectoryPerson} {onAnnounce} onDeleted={onRecordDeleted} {onSplitCommitted} {onOpenCardDAVConflict} {onOpenCardDAVSettings} onSetUpTracking={sweepConfigured === false ? () => onOpenSettings?.('people_catalog') : undefined} />{/key}
        {:else if person && profileID === null}<Button label={saving ? 'Saving…' : 'Save'} disabled={saving} onclick={() => void savePerson()} />
        {:else if directory.detailLoading && durablePersonID !== null && !details}<span class="header-status" role="status">Loading details…</span>{/if}
      {/snippet}
    </PersonHeader>
    {#if archiveFailure && archiveFailure.owner === savedProfile}
      {@const retry = archiveFailure.retry}
      <!-- Retry removes its own notice, so focus moves to More actions, where Archive appears. -->
      <div class="archive-notice"><InlineNotice message={archiveFailure.message} actionLabel={retry ? 'Retry' : undefined} onaction={retry && (() => { page?.querySelector<HTMLElement>('[aria-label="More actions"]')?.focus(); retry(); })} /></div>
    {/if}
    {#if touch.current && (profileID === null || savedProfile?.structuredProfile)}<PersonQuickActions {name} {routes} />{/if}
  {/if}
  {#if controller.timelineLoading && !detail && durablePersonID === null}
    <p role="status">Loading…</p>{#if onBack}<Button label="Back to People" onclick={onBack} />{/if}
  {:else if controller.detailMissing && durablePersonID === null}
    <EmptyState title="Person or domain not found" />
    {#if onBack}<Button label="Back to People" onclick={onBack} />{/if}
  {:else if !detail && durablePersonID === null}
    <EmptyState title={controller.timelineError ?? 'Select a person or domain'} />
    {#if onBack}<Button label="Back to People" onclick={onBack} />{/if}
    {#if controller.timelineError && target}<Button label="Retry" onclick={() => target && controller.openTarget(target, predicate)} />{/if}
  {:else}
    {#if directory.promotionError}<InlineNotice message="Couldn't save this person." details={directory.promotionError} actionLabel="Retry" onaction={() => void savePerson()} />{/if}
    {#if controller.timelineError}
      <div class="summary-error" role="alert"><span>{controller.timelineError}</span><Button label="Retry" onclick={() => target && controller.openTarget(target, predicate)} /></div>
    {/if}
    {#if !filesOpen && !details && (controller.headerState === 'normal' || !scope)}
      <div class="calendar">
        {#if domain}
          <DomainCalendar bind:year={domainYear} {client} {domain} revision={detail?.cache_revision ?? ''} firstAt={controller.firstContactAt} lastAt={controller.lastContactAt} {selectedDate} onDateChange={(date) => selectedDate = date} />
        {:else if scope}
          <RelationshipCalendar calendar={controller.relationshipCalendar} loading={controller.relationshipCalendarLoading} error={controller.relationshipCalendarError}
            year={controller.relationshipCalendarYear} firstYear={controller.relationshipCalendarFirstYear} currentYear={controller.relationshipCalendarCurrentYear}
            {selectedDate} {since} title="Activity" onDateChange={(date) => selectedDate = date}
            onYearChange={(year) => { selectedDate = null; void controller.loadRelationshipYear(year); }} />
        {:else}
          <EmptyState title="No items match this view" />
        {/if}
      </div>
    {/if}
    <div class="tabs">
      <SegmentedControl ariaLabel="Person tabs" value={details ? 'details' : filesOpen ? 'files' : 'messages'}
        options={[{ value: 'messages', label: 'Messages' }, { value: 'files', label: 'Files' }, { value: 'details', label: 'Details' }]}
        onchange={(value) => { details = value === 'details'; if (!details && filesOpen !== (value === 'files')) onFilesToggle(value === 'files'); }} />
    </div>
    {#if !details && (scope || (filesOpen && profileID !== null))}
      {#key `${target}:${controller.activityRevision}:${detail?.cache_revision}`}
        {#if filesOpen}
          {@render files()}
        {:else if scope}
          <PersonMessages {client} target={target!} predicate={context} identityScope={scope} {period} {onFiltersChange} {onOpenPerson} {onOpenMeeting} {onOpenSettings} {onMessagesTableChange} onOpenFiles={() => onFilesToggle(true)} onClearPeriod={() => selectedDate = null} />
        {/if}
      {/key}
    {/if}
  {/if}
  <div class="details" hidden={!details} data-scroll-pane {@attach overlayScrollbars({ axis: 'y' })}>
    {#if profileID !== null && details}
      {#key profileID}<PersonDetails {onOpenMeeting} {sweepConfigured} {client} {directory} personID={profileID} reported={headerConflict} onOpenPerson={onOpenDirectoryPerson} {onAnnounce} {onOpenSettings} />{/key}
    {/if}
    {#if detail && !controller.detailMissing}
      {#if profileID === null || !directory.detailLoading}
        <PersonAddresses {detail} profileParticipants={savedProfile?.person?.participant_ids} {onAnnounce} listedInDetails={savedProfile?.structuredProfile?.contact_points ?? []} onUnlinkParticipants={(a, b) => controller.unlinkParticipants(a, b).then(refreshSaved)} />
      {/if}
      {#if controller.headerState === 'no-mail'}
        <EmptyLine message={`No messages with ${savedProfile?.person?.display_name ?? person?.display_label ?? 'this person'} yet`} />
      {:else if 'domain' in detail}
        <p>{detail.activity_count.toLocaleString()} items{#if detail.activity_count > 0 && detail.first_at && detail.last_at} · {formatContactDate(detail.first_at)} – {formatContactDate(detail.last_at)}{/if} · {(detail as DomainSummary).person_count.toLocaleString()} people</p>
      {/if}
    {/if}
  </div>
  {#if mergeOpen}<MergePeopleDialog {client} {controller} personID={profileID} participantID={person?.id ?? null} {name} onReconcile={onReconcilePersonMerge} onOpenPerson={onOpenDirectoryPerson} onClose={() => mergeOpen = false} />{/if}
</section>

<style>
  .header-status { color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .person-page { display: flex; min-width: 0; min-height: 0; width: 100%; height: 100%; flex-direction: column; overflow: auto; }
  .archive-notice { flex: none; padding: var(--space-group) var(--space-pane) 0; }
  .calendar { width: 100%; max-width: 960px; margin-inline: auto; padding: var(--pane-pad-y) var(--page-gutter); box-sizing: border-box; }
  /* Messages | Files | Details: a 28 segmented control 8 below the header, at the pane's 16 inset. */
  .tabs { flex: none; padding: var(--space-group) var(--space-pane); border-bottom: 1px solid var(--border-muted); }
  .files { display: flex; min-height: 400px; flex: 1; padding: var(--pane-pad-y) var(--page-gutter) var(--page-gutter); }
  /* The Details pane uses zero-gutter overlay scrollbars, so rows keep a 16 inset on both sides and never
   * shift when the bar appears. 16 above, 24 between sections, and 32 after the last one. It fills its
   * column up to 880. Desktop Details scrolls below the header and tabs; a header too tall to leave it, or
   * Files, 400 scrolls the whole person page, as Details always does on phones. */
  .details:not([hidden]) { display: flex; min-height: 400px; flex: 1; flex-direction: column; gap: var(--space-section); padding-block: var(--space-pane) var(--space-end); }
  .details > :global(*:not(.kit-scrollbar)) { width: 100%; max-width: 880px; box-sizing: border-box; }
  .details > :global(p) { margin: 0; color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .summary-error { display: flex; align-items: center; gap: var(--space-group); padding: var(--space-group) var(--space-pane); }
  @media (max-width: 640px) {
    .tabs, .archive-notice { padding-inline: var(--page-gutter); }
    .details:not([hidden]) { min-height: 0; flex: none; overflow: visible; will-change: auto; padding-inline: var(--page-gutter); }
  }
</style>
