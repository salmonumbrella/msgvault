<script lang="ts">
  import { Card } from '@kenn-io/kit-ui';
  import { untrack } from 'svelte';
  import type { APIClient } from '../../api/client';
  import type { DirectoryController } from '../../directory/controller.svelte';
  import EmptyLine from '../common/EmptyLine.svelte';
  import DetailSection from './DetailSection.svelte';
  import PersonMeetings from './PersonMeetings.svelte';
  import PersonFacts from './PersonFacts.svelte';
  import OrganizationEmploymentTab from '../directory/OrganizationEmploymentTab.svelte';
  import RelationshipsTab from '../directory/RelationshipsTab.svelte';
  import PersonNetwork from '../directory/PersonNetwork.svelte';
  import PersonOpenLoops from '../directory/PersonOpenLoops.svelte';
  import PersonAgenda from '../directory/PersonAgenda.svelte';
  import PersonBriefCard from '../directory/PersonBriefCard.svelte';
  let { client, directory, personID, onOpenPerson = () => undefined, onAnnounce, onOpenSettings, sweepConfigured, onOpenMeeting }:
    { client: APIClient; directory: DirectoryController; personID: number; onOpenPerson?: (id: number) => void;
      onOpenMeeting?: (meeting: import('../../api/generated/models').MeetingRef) => void; sweepConfigured?: boolean; onAnnounce?: (text: string) => void; onOpenSettings?: (category?: string) => void } = $props();
  let organizationRequest = $state<{ id: number; key: number }>();
  let requestKey = 0;
  const profile = $derived(directory.selectedPersonID === personID ? directory.profile : null);
  const entity = $derived(directory.selectedPersonID === personID ? directory.entity : null);
  $effect(() => { const owner = profile, collection = entity; if (owner) untrack(() => void collection?.load()); });
</script>

<div class="dossier">
  {#if profile}
    <Card><PersonBriefCard {client} {personID} refreshKey={String(profile.person?.revision)} {onAnnounce} onSetUp={sweepConfigured === false ? () => onOpenSettings?.('people_catalog') : undefined} /></Card>
    <Card><PersonAgenda {client} {personID} refreshKey={String(profile.person?.revision)} {onAnnounce} onSetUp={() => onOpenSettings?.('tasks')} /></Card>
    <Card><PersonOpenLoops {client} {personID} refreshKey={String(profile.person?.revision)} /></Card>
    {#if entity}
      <Card><OrganizationEmploymentTab controller={entity} {personID} {organizationRequest} {onOpenPerson} /></Card>
      <Card><RelationshipsTab {client} controller={entity} {personID} personName={profile.person?.display_name} {onOpenPerson} /></Card>
      <Card class="network"><PersonNetwork controller={entity} {onOpenPerson} onOpenOrganization={(id) => organizationRequest = { id, key: ++requestKey }} /></Card>
    {/if}
    <Card><PersonFacts {client} {personID} {profile} {entity} onManageFields={() => onOpenSettings?.('people_catalog')} refreshKey={profile.person} onSetUp={sweepConfigured === false ? () => onOpenSettings?.('people_catalog') : undefined} /></Card>
    {#if profile.person}
      <Card>
        {#if profile.person.participant_ids.length > 0}<PersonMeetings {client} {personID} refreshKey={String(profile.person.revision)} {onOpenMeeting} />
        {:else}<DetailSection title="Meetings"><EmptyLine message="No meetings yet" /></DetailSection>{/if}
      </Card>
    {/if}
  {/if}
</div>

<style>
  /* Cards 24 apart, at most 880 wide, inset like the sections beside it. */
  .dossier { display: flex; width: 100%; max-width: calc(880px + 2 * var(--page-gutter)); min-width: 0; box-sizing: border-box; flex-direction: column; gap: var(--space-section); padding: var(--space-pane) var(--page-gutter) var(--space-end); }
  /* An empty Network renders nothing, so its card goes too. */
  .dossier > :global(.network:not(:has(section))) { display: none; }
</style>
