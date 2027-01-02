<script lang="ts">
  import { Card } from '@kenn-io/kit-ui';
  import InlineNotice from '../common/InlineNotice.svelte';
  import { untrack } from 'svelte';
  import type { DirectoryController } from '../../directory/controller.svelte';
  import { formatContactDate } from '../../directory/labels';
  import PersonFields from './PersonFields.svelte';
  import DetailRow from './DetailRow.svelte';
  let { directory, personID, reported, onAnnounce }:
    { directory: DirectoryController; personID: number; reported?: import('../../directory/models').DirectoryProfileConflict; onAnnounce?: (message: string) => void } = $props();
  const profile = $derived(directory.selectedPersonID === personID ? directory.profile : null);
  const bundle = $derived(directory.selectedPersonID === personID ? directory.detail : null);
  $effect(() => { const owner = profile; if (owner) untrack(() => void owner.reloadDefinitions()); });
</script>

<div class="details">
  {#if directory.detailLoading}<p role="status">Loading details…</p>{/if}
  {#if bundle}
    {@const errors = Object.entries(bundle.errors).filter(([section]) => section !== 'attributes' || !profile).map(([, message]) => message)}
    {#if bundle.personNotFound}<InlineNotice message="This person isn't in your archive anymore." />
    {:else if errors.length}<InlineNotice message="Couldn't load these details." details={errors.join('\n')} actionLabel="Retry" onaction={() => void (profile ? profile.reload() : directory.loadSelection(personID))} />{/if}
  {/if}
  {#if profile}
    {@const contact = bundle?.contactState}
    <Card level="raised">
      <PersonFields controller={profile} {reported} {onAnnounce} overdue={contact?.cadence_status === 'overdue'}>
        {#snippet summary()}
          {#if contact && (contact.interaction_count > 0 || contact.last_contact_at)}
            <DetailRow label="Last contact">
              <span>{#if contact.last_contact_at}{formatContactDate(contact.last_contact_at)}{' · '}{/if}{contact.interaction_count.toLocaleString()} {contact.interaction_count === 1 ? 'interaction' : 'interactions'}</span>
            </DetailRow>
          {/if}
        {/snippet}
      </PersonFields>
    </Card>
  {/if}
</div>
<style>
  /* L2: sections 24 apart; the pane around them fills to 880 and ends 32 below the last one. */
  .details { display: flex; min-width: 0; flex-direction: column; gap: var(--space-section); }
  .details > p { margin: 0; color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
</style>
