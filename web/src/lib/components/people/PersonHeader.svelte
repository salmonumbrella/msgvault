<script lang="ts">
  import type { Snippet } from 'svelte';
  import { Avatar, IconButton, InlineRename, Notice } from '@kenn-io/kit-ui';
  import ArrowLeft from '@lucide/svelte/icons/arrow-left';
  import CalendarClock from '@lucide/svelte/icons/calendar-clock';
  import Pencil from '@lucide/svelte/icons/pencil';
  import type { APIClient } from '../../api/client';
  import type { ContactState } from '../../api/generated/models';
  import type { DirectoryProfileConflict, DirectoryProfileOperationBlocked } from '../../directory/models';
  import type { DirectoryProfileController } from '../../directory/profile-controller.svelte';
  import { contactFrequency, deathText, keepInTouch } from '../../people/keep-in-touch';
  import { attributeText, photoPatch } from '../../people/person-header';
  import { identityHue, initialsFor } from '../../util/identity';
  import IdentityAvatar from '../common/IdentityAvatar.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import KeepInTouchMenu from './KeepInTouchMenu.svelte';
  import PersonHeaderDetails from './PersonHeaderDetails.svelte';

  let { client, name, email = '', domain = false, profile = null, contactState, role = null, reported = $bindable(), onBack, onOpenDetails, onAnnounce, actions }: {
    client: APIClient;
    name: string; email?: string; domain?: boolean;
    /** Set for a saved person only; without it the header writes nothing. */
    profile?: DirectoryProfileController | null;
    contactState?: ContactState;
    role?: string | null;
    /** The conflict the header's notice shows, so that Details doesn't repeat it. */
    reported?: DirectoryProfileConflict;
    onBack?: () => void; onOpenDetails: () => void; onAnnounce?: (message: string) => void; actions?: Snippet;
  } = $props();

  let width = $state(0);
  const size = $derived(domain ? 40 : width > 0 && width < 480 ? 56 : 96);
  const pronouns = $derived(profile ? attributeText(profile.attributes) : null);
  const photo = $derived(profile?.structuredProfile?.media.find(item => item.media_kind === 'photo' && item.has_data));
  const photoURL = $derived(photo && `/api/v1/people/${photo.person_id}/profile/media/${photo.envelope.id}/content`);
  let now = $state(new Date());
  $effect(() => {
    const timer = setInterval(() => now = new Date(), 15_000);
    return () => clearInterval(timer);
  });
  const death = $derived(profile ? deathText(profile.structuredProfile) : null);
  const frequency = $derived(profile ? contactFrequency(profile.attributes) : null);
  const reminder = $derived(frequency ? keepInTouch(contactState, frequency.current[0]?.value.integer, now) : null);

  let fileInput = $state<HTMLInputElement>();
  let nameButton = $state<HTMLButtonElement>();
  // Each records whose header it belongs to, so it never shows on the next person opened.
  let renaming = $state.raw<DirectoryProfileController | null>(null);
  let failure = $state.raw<{ owner: DirectoryProfileController; message: string; conflict?: DirectoryProfileConflict; covered?: () => boolean } | null>(null);
  let renameSaving = $state(false);
  const notice = $derived.by(() => {
    if (!failure || failure.owner !== profile) return null;
    if (!failure.conflict) return { message: failure.message };
    const conflict = failure.owner.conflict;
    if (conflict !== failure.conflict) return null;
    const changed = failure.owner.hasUnresolvedConflict;
    return { message: changed ? 'This person changed since you opened it.' : failure.message, details: conflict.message, reload: changed };
  });
  $effect(() => { reported = notice ? failure?.conflict : undefined; });

  async function save(owner: DirectoryProfileController, write: () => Promise<void | DirectoryProfileOperationBlocked>, message = "Couldn't save this person.", covered?: () => boolean): Promise<boolean> {
    failure = null;
    const blocked = await write();
    if (!blocked && owner.draft === null) return true;
    if (owner.conflict) failure = { owner, message, conflict: owner.conflict, covered };
    return false;
  }

  async function rename(next: string): Promise<false | void> {
    const owner = profile;
    if (!owner) return;
    renameSaving = true;
    try {
      if (!await save(owner, () => owner.rename(next || null))) return false;
    } finally { renameSaving = false; }
  }

  async function changePhoto(): Promise<void> {
    const owner = profile, file = fileInput?.files?.[0];
    if (!owner || !file) return;
    // Choosing the same file again must still count as a change.
    fileInput!.value = '';
    try {
      await save(owner, () => owner.patchProfile(() => photoPatch(file, photo)), "Couldn't save the photo.");
    } catch (cause) {
      failure = { owner, message: cause instanceof Error ? cause.message : "Couldn't save the photo." };
    }
  }
</script>

{#if reminder?.banner}
  <div class="header-notice">
    <Notice variant="inline" live={false} tone={reminder.banner.tone} toneLabel="Keep in touch" message={reminder.banner.text}>
      {#snippet icon()}<CalendarClock aria-hidden="true" />{/snippet}
    </Notice>
  </div>
{/if}
<header bind:clientWidth={width}>
  {#if onBack}<IconButton ariaLabel="Back to People" onclick={onBack}><ArrowLeft size={16} aria-hidden="true" /></IconButton>{/if}
  <div class="portrait">
    <!-- kit-ui-check-ignore: the custom identity tile is the control that opens the person's details. -->
    <button class="avatar" type="button" tabindex="-1" aria-label="Open details" title={reminder?.ring?.label} data-ring={reminder?.ring?.tone} style:--avatar-hue={identityHue(email || name)} onclick={onOpenDetails}>
      {#if reminder?.ring}
        <Avatar {name} initials={initialsFor(name)} colorKey={email || name} {size} src={photoURL} ring={reminder.ring} decorative />
      {:else if photoURL}
        <Avatar {name} colorKey={email || name} shape="rounded" {size} src={photoURL} decorative />
      {:else}
        <IdentityAvatar label={name} seed={email || name} shape={domain ? 'domain' : 'person'} {size} />
      {/if}
    </button>
    {#if profile}
      <IconButton class="change-photo" size="sm" surface="outline" ariaLabel="Change photo" ariaDisabled={!profile.canWriteProfile} onclick={() => fileInput?.click()}><Pencil size={14} aria-hidden="true" /></IconButton>
      <input bind:this={fileInput} type="file" accept="image/jpeg,image/png,image/webp,image/gif" hidden onchange={() => void changePhoto()} />
    {/if}
  </div>
  <div class="identity">
    <div class="title">
      {#if profile && renaming === profile}
        <span class="field"><InlineRename name={profile.person?.display_name ?? ''} ariaLabel="Name" disabled={!renameSaving && !profile.canWritePerson} onsave={rename} onclose={() => renaming = null} returnFocus={() => nameButton} /></span>
      {:else}
        <h2><button bind:this={nameButton} type="button" title={profile ? 'Rename' : undefined} disabled={profile ? !profile.canWritePerson : false} onclick={() => { if (profile) renaming = profile; else onOpenDetails(); }}>{name}</button></h2>
        {#if pronouns}<span class="meta">{pronouns}</span>{/if}
      {/if}
    </div>
    {#if death}<span class="meta">{death}</span>{/if}
    {#if role}<span class="role">{role}</span>{/if}
    {#if email && email !== name}<span class="meta">{email}</span>{/if}
    {#if profile}
      {#key profile}<PersonHeaderDetails {client} {profile} {now} {onAnnounce} save={write => save(profile, write)} />{/key}
    {/if}
  </div>
  <div class="actions">
    {#if profile && frequency && reminder}
      {#key profile}<KeepInTouchMenu {profile} group={frequency} label={reminder.label} save={(write, covered) => save(profile, write, undefined, covered)} />{/key}
    {/if}
    <div class="record-actions">{@render actions?.()}</div>
  </div>
</header>
{#if notice && !failure?.covered?.()}
  <div class="header-notice"><InlineNotice message={notice.message} details={notice.details} actionLabel={notice.reload ? 'Reload' : undefined} onaction={notice.reload ? () => void profile?.reload() : undefined} /></div>
{/if}

<style>
  /* Padded 12/16, top-aligned: the avatar, then 12, then the name (Title) over the role and email (Meta), the
   * facts and the tags; Keep in touch, Merge with… and ⋯ are 28, 8 apart, level with the name. A narrow pane
   * moves them under it rather than crushing it. */
  header { display: flex; flex: none; flex-wrap: wrap; row-gap: var(--space-group); column-gap: var(--space-box); align-items: flex-start; padding: var(--space-box) var(--space-pane); border-bottom: 1px solid var(--border-muted); }
  .portrait { position: relative; display: flex; flex: none; }
  /* The pencil sits over the avatar's lower right corner, on the surface so it reads against a photo. */
  .portrait :global(.change-photo) { position: absolute; right: calc(-1 * var(--space-3)); bottom: calc(-1 * var(--space-3)); background: var(--bg-surface); }
  .identity { display: flex; min-width: 0; flex: 1 1 14rem; flex-direction: column; align-items: flex-start; }
  .title { display: flex; max-width: 100%; flex-wrap: wrap; align-items: baseline; column-gap: var(--space-group); align-self: stretch; }
  h2 { min-width: 0; margin: 0; font-size: var(--type-title-size); font-weight: 600; line-height: var(--type-title-line); overflow-wrap: anywhere; }
  button { padding: 0; border: 0; background: none; color: inherit; font: inherit; text-align: left; cursor: pointer; }
  button:disabled { cursor: default; }
  h2 button:hover:not(:disabled) { text-decoration: underline; }
  /* kit-ui-check-ignore: this button frames the custom identity tile. */
  .avatar { display: flex; flex: none; }
  /* A ringed tile keeps IdentityAvatar's colours. Not the background shorthand, which would fill the ring's gap. */
  .portrait :global(.kit-avatar--ring) { background-color: hsl(var(--avatar-hue) 55% 45% / 0.13); color: hsl(var(--avatar-hue) 40% 28%); }
  :global(.dark) .portrait :global(.kit-avatar--ring) { background-color: hsl(var(--avatar-hue) 55% 65% / 0.14); color: hsl(var(--avatar-hue) 45% 74%); }
  /* The ring takes the banner icon's accents; the kit's darker ink reads brown and maroon beside them. */
  .portrait :global([data-ring='danger'] svg) { color: var(--accent-red); }
  .portrait :global([data-ring='warning'] svg) { color: var(--accent-amber); }
  .portrait :global([data-ring='success'] svg) { color: var(--accent-green); }
  .field { display: flex; width: min(100%, 22rem); }
  .actions { flex-direction: row; align-items: center; display: flex; flex-wrap: wrap; gap: var(--space-group); }
  /* Merge with… and ⋯ stay together when a long Keep in touch pushes them to the next row. */
  .record-actions { display: flex; align-items: center; gap: var(--space-group); }
  .meta, .role { max-width: 100%; font-size: var(--type-meta-size); line-height: var(--type-meta-line); overflow-wrap: anywhere; }
  .meta { color: var(--text-muted); }
  .header-notice { flex: none; padding: var(--space-group) var(--space-pane) 0; }
  /* On a phone the name keeps the row, and the actions go under it, 8 below, at the header's left inset,
   * wrapping 8 apart when they don't fit one row. */
  @media (max-width: 640px) {
    header { padding-inline: var(--page-gutter); }
    .identity { flex-basis: 0; }
    .actions { flex-basis: 100%; }
    .header-notice { padding-inline: var(--page-gutter); }
  }
</style>
