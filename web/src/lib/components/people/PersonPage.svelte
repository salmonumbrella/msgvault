<script lang="ts" module>
  export type PersonSection = 'timeline' | 'messages' | 'details' | 'dossier';
</script>

<script lang="ts">
  import { untrack } from 'svelte';
  import { MediaQuery } from 'svelte/reactivity';
  import { recordingSelection } from '../../archive/recording-selection';
  import { contactRoutes } from '../../people/contact-links';
  import PersonQuickActions from './PersonQuickActions.svelte';
  import { Button, EmptyState, MEDIA, overlayScrollbars, SegmentedControl } from '@kenn-io/kit-ui';
  import EmptyLine from '../common/EmptyLine.svelte';
  import type { APIClient } from '../../api/client';
  import type { DirectoryController } from '../../directory/controller.svelte';
  import type { DirectoryProfileConflict } from '../../directory/models';
  import PersonDetails from './PersonDetails.svelte';
  import PersonDossier from './PersonDossier.svelte';
  import PersonHistory from './PersonHistory.svelte';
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
    onOpenFileItem, onOpenFileConversation, onReconcilePersonMerge, onIdentityChange, personFilePresentation = 'files', personFileDirections = ['from_person'],
    onPersonFilePresentationChange, onPersonFileDirectionsChange, onFiltersChange, onMessagesTableChange,
    section = $bindable<PersonSection>('timeline'), selectedDate = $bindable<string | null>(null), domainYear = $bindable<number | null>(null),
    sort = $bindable<FileSearchSort>({ field: 'occurred_at', direction: 'desc' }), filenameQuery = $bindable(''), mimeFamilies = $bindable<FileMIMEFamily[]>([]) }:
    { client: APIClient; directory: DirectoryController; onRecordDeleted?: (personID: number) => void; onSplitCommitted?: (context: import('../../directory/person-merge-history-controller.svelte').PersonSplitCommittedContext) => void | Promise<void>; onOpenCardDAVConflict?: (id: number) => void; onOpenCardDAVSettings?: () => void; controller: RelationshipsController; target: string | null; filesOpen: boolean; predicate: ExplorePredicate; durablePersonID?: number | null;
      onReconcilePersonMerge: (context: RelationshipsMergeContext, participantsLinked?: boolean, success?: PersonMergeSuccess) => Promise<void>; onIdentityChange?: () => Promise<void>;
      onFilesToggle: (value: boolean) => void; onBack?: () => void;
      onOpenDirectoryPerson?: (id: number) => void; onAnnounce?: (message: string) => void; onOpenPerson?: (id: number) => void;
      sweepConfigured?: boolean; onConfigureVisualSearch?: () => void; onOpenMeeting?: (meeting: Pick<MeetingRef, 'message_id'> & Partial<Pick<MeetingRef, 'conversation_id'>>) => void; onOpenSettings?: (category?: string) => void; onOpenFileItem?: (key: string) => void;
      onOpenFileConversation?: (key: string, messageID: number, conversationID: number) => void;
      personFilePresentation?: 'media' | 'files'; personFileDirections?: PersonFileDirection[];
      section?: PersonSection; selectedDate?: string | null; domainYear?: number | null; sort?: FileSearchSort; filenameQuery?: string; mimeFamilies?: FileMIMEFamily[];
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
  // Whether there is a person or domain to show; a saved person shows before their activity loads.
  const ready = $derived(durablePersonID !== null || Boolean(detail && !controller.detailMissing));
  const savedProfile = $derived(directory.selectedPersonID === profileID ? directory.profile : null);
  const savedEntity = $derived(profileID !== null && directory.selectedPersonID === profileID ? directory.entity : null);
  let width = $state(0);
  const wide = $derived(!domain && width >= 768);
  // A wide page shows Details beside the tabs, so a Details choice shows Timeline there until it narrows.
  const active = $derived.by(() => {
    if (section === 'details' && !wide) return 'details';
    if (filesOpen) return 'files';
    if (domain) return 'messages';
    return section === 'details' ? 'timeline' : section;
  });
  const detailsShown = $derived(wide || active === 'details');
  const reference = $derived(profileID !== null ? `person:${profileID}` : scope?.kind === 'person' ? `participant:${scope.id}` : null);
  const tabs = $derived(domain ? [{ value: 'messages', label: 'Messages' }, { value: 'files', label: 'Files' }, { value: 'details', label: 'Details' }] : [
    { value: 'timeline', label: 'Timeline' }, { value: 'messages', label: 'Messages' },
    ...(wide ? [] : [{ value: 'details', label: 'Details' }]),
    { value: 'files', label: 'Files' },
    ...(profileID === null ? [] : [{ value: 'dossier', label: 'Dossier' }]),
  ]);
  function selectTab(value: string): void {
    if (value !== 'files') section = value as PersonSection;
    else if (section === 'details') section = 'timeline';
    // Details covers Files without adding a history entry.
    if (value !== 'details' && filesOpen !== (value === 'files')) onFilesToggle(value === 'files');
  }
  let detailsPane = $state<HTMLElement>();
  function openDetails(): void {
    if (wide) detailsPane?.focus();
    else section = 'details';
  }
  // Dossier reads the jobs itself, so the header and Dossier never both start the read.
  $effect(() => {
    const entity = savedEntity;
    if (active !== 'dossier') untrack(() => void entity?.loadEmploymentProjection());
  });
  const role = $derived.by(() => {
    const job = savedEntity?.employmentProjection;
    return job ? displayClaimValue({ title: job.title, role: job.role, organization: job.organization_name }, 'employment') : null;
  });
  const routes = $derived(contactRoutes(savedProfile?.structuredProfile?.contact_points, person?.identifiers));
  const name = $derived(domain ?? savedProfile?.person?.display_name ?? person?.display_label ?? 'Person');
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

{#snippet calendar()}
  {#if controller.headerState === 'normal' || !scope}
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
{/snippet}

<section class="person-page" role="group" aria-label="Person page" bind:clientWidth={width} {@attach overlayScrollbars()}>
  {#if ready}
    <PersonHeader {client} {name} {email} domain={Boolean(domain)} profile={profileID === null ? null : savedProfile} {role} bind:reported={headerConflict} {onBack} {onAnnounce} onOpenDetails={openDetails}>
      {#snippet actions()}
        {#if !domain}<Button label="Merge with…" onclick={() => mergeOpen = true} />{/if}
        {#if profileID !== null && savedProfile}{#key savedProfile}<PersonRecordActions {client} controller={savedProfile} personID={profileID} {name} identifiers={person?.identifiers} {role} onOpenPerson={onOpenDirectoryPerson} {onAnnounce} onDeleted={onRecordDeleted} {onSplitCommitted} {onOpenCardDAVConflict} {onOpenCardDAVSettings} onSetUpTracking={sweepConfigured === false ? () => onOpenSettings?.('people_catalog') : undefined} />{/key}
        {:else if person && profileID === null}<Button label={saving ? 'Saving…' : 'Save'} disabled={saving} onclick={() => void savePerson()} />
        {:else if directory.detailLoading && durablePersonID !== null && !detailsShown}<span class="header-status" role="status">Loading details…</span>{/if}
      {/snippet}
    </PersonHeader>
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
    {#if domain && active === 'messages'}{@render calendar()}{/if}
  {/if}
  <div class="columns" class:wide hidden={!ready}>
    {#if ready}
      <div class="tabs">
        <SegmentedControl ariaLabel="Person tabs" value={active} options={tabs} onchange={selectTab} />
      </div>
      <div class="section" hidden={active === 'details'} data-scroll-pane {@attach overlayScrollbars({ axis: 'y' })}>
        {#if active === 'timeline' && reference}
          {#key `${reference}:${controller.activityRevision}`}
            <PersonHistory {client} {reference} {name}
              onOpenDay={scope ? (date) => { selectedDate = date; section = 'messages'; } : undefined}
              onOpenMessage={onOpenFileItem && ((id) => onOpenFileItem(recordingSelection(id)))}
              onOpenConversation={onOpenFileItem && onOpenFileConversation && ((id, anchor) => anchor ? onOpenFileConversation(`conversation:${id}`, anchor, id) : onOpenFileItem(`conversation:${id}`))}
              onOpenPerson={onOpenDirectoryPerson}
              onOpenMeeting={onOpenMeeting && ((id) => onOpenMeeting({ message_id: id }))} />
          {/key}
        {:else if active === 'dossier' && profileID !== null}
          {#key profileID}<PersonDossier {client} {directory} personID={profileID} {sweepConfigured} onOpenPerson={onOpenDirectoryPerson} {onOpenMeeting} {onOpenSettings} {onAnnounce} />{/key}
        {:else if active === 'messages' || active === 'files'}
          {#if active === 'messages' && !domain}{@render calendar()}{/if}
          {#if scope || (filesOpen && profileID !== null)}
            {#key `${target}:${controller.activityRevision}:${detail?.cache_revision}`}
              {#if filesOpen}
                {@render files()}
              {:else if scope}
                <PersonMessages {client} target={target!} predicate={context} identityScope={scope} {period} {onFiltersChange} {onOpenPerson} {onOpenMeeting} {onOpenSettings} {onMessagesTableChange} onOpenFiles={() => onFilesToggle(true)} onClearPeriod={() => selectedDate = null} />
              {/if}
            {/key}
          {/if}
        {/if}
      </div>
    {/if}
    <div class="details" role="region" aria-label="Details" tabindex="-1" bind:this={detailsPane} hidden={!detailsShown} data-scroll-pane {@attach overlayScrollbars({ axis: 'y' })}>
      {#if profileID !== null}
        {#key profileID}<PersonDetails {directory} personID={profileID} reported={headerConflict} {onAnnounce} />{/key}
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
  </div>
  {#if mergeOpen}<MergePeopleDialog {client} {controller} personID={profileID} participantID={person?.id ?? null} {name} onReconcile={onReconcilePersonMerge} onOpenPerson={onOpenDirectoryPerson} onClose={() => mergeOpen = false} />{/if}
</section>

<style>
  .header-status { color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .person-page { display: flex; min-width: 0; min-height: 0; width: 100%; height: 100%; flex-direction: column; overflow: auto; }
  .calendar { width: 100%; max-width: 960px; margin-inline: auto; padding: var(--pane-pad-y) var(--page-gutter); box-sizing: border-box; }
  /* One grid holds the tabs, the open section and Details, so crossing the breakpoint remounts nothing.
   * Each column scrolls below the header; a header too tall to leave it 400 scrolls the whole person page. */
  .columns:not([hidden]) { display: grid; min-width: 0; flex: 1 1 0; grid-template-columns: minmax(0, 1fr); grid-template-rows: auto minmax(400px, 1fr); }
  .columns.wide:not([hidden]) { grid-template-columns: minmax(300px, 3fr) minmax(0, 10fr); }
  /* A 28 segmented control 8 below the header, at the pane's 16 inset. It scrolls sideways when it can't fit. */
  .tabs { grid-row: 1; min-width: 0; overflow-x: auto; padding: var(--space-group) var(--space-pane); border-bottom: 1px solid var(--border-muted); }
  .tabs > :global(*) { width: max-content; }
  /* The panes scroll what they hold, so their content never stretches the grid. */
  .section:not([hidden]), .details:not([hidden]) { contain: size; }
  /* Each section carries its own inset. */
  .section:not([hidden]) { display: flex; grid-row: 2; min-width: 0; min-height: 0; flex-direction: column; padding-inline: 0; }
  .files { display: flex; min-height: 400px; flex: 1; padding: var(--pane-pad-y) var(--page-gutter) var(--page-gutter); }
  /* The Details pane uses zero-gutter overlay scrollbars, so rows keep a 16 inset on both sides and never
   * shift when the bar appears. 16 above, 24 between sections, and 32 after the last one. */
  .details:not([hidden]) { display: flex; grid-row: 2; min-width: 0; min-height: 0; flex-direction: column; gap: var(--space-section); padding-block: var(--space-pane) var(--space-end); }
  .details > :global(*:not(.kit-scrollbar)) { width: 100%; max-width: 880px; box-sizing: border-box; }
  .details > :global(p) { margin: 0; color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  /* Wide: Details on the left, the tabs and their section on the right. */
  .wide > .tabs, .wide > .section:not([hidden]) { grid-column: 2; }
  /* The tabs line up with the top of the Details card. */
  .wide > .tabs { padding-top: var(--space-pane); }
  /* 8 here and the section's own 16 leave 24 between the columns. */
  .wide > .details:not([hidden]) { grid-column: 1; grid-row: 1 / -1; padding-right: var(--space-group); }
  .summary-error { display: flex; align-items: center; gap: var(--space-group); padding: var(--space-group) var(--space-pane); }
  @media (max-width: 640px) {
    .tabs { padding-inline: var(--page-gutter); }
    .columns:not([hidden]) { flex: 1 0 auto; grid-template-rows: auto 1fr; }
    .section:not([hidden]), .details:not([hidden]) { contain: none; overflow: visible; will-change: auto; }
    .details:not([hidden]) { padding-inline: var(--page-gutter); }
  }
</style>
