<script lang="ts">
  import { Chip, ChipStack, copyToClipboard, IconButton, InlineRename, Menu, MenuContent, MenuItem, MenuTrigger } from '@kenn-io/kit-ui';
  import ArrowUpRight from '@lucide/svelte/icons/arrow-up-right';
  import ChevronDown from '@lucide/svelte/icons/chevron-down';
  import X from '@lucide/svelte/icons/x';
  import { listCommunicationServices } from '../../api/generated/api/api';
  import type { APIClient } from '../../api/client';
  import type { CommunicationService, PersonContactPoint } from '../../api/generated/models';
  import type { DirectoryProfileOperationBlocked } from '../../directory/models';
  import type { DirectoryProfileController } from '../../directory/profile-controller.svelte';
  import PersonGroups from './PersonGroups.svelte';
  import { focusAfterRemove, linkKey, linkPoint, linkText, localTime, newTags, placeOf, profileLink, webLink } from '../../people/person-header';

  let { client, profile, save, onAnnounce }: {
    client: APIClient;
    profile: DirectoryProfileController;
    /** Runs one header write and reports whether it was saved. */
    save: (write: () => Promise<void | DirectoryProfileOperationBlocked>) => Promise<boolean>;
    onAnnounce?: (message: string) => void;
  } = $props();

  let now = $state(new Date());
  $effect(() => {
    const timer = setInterval(() => now = new Date(), 15_000);
    return () => clearInterval(timer);
  });
  const structured = $derived(profile.structuredProfile);
  const place = $derived(placeOf(structured));
  const time = $derived(localTime(structured, now));
  const links = $derived((structured?.contact_points ?? []).filter(point => point.address_kind === 'url' || point.address_kind === 'social' || point.address_kind === 'username'));
  const texts = $derived(links.map(linkText));
  const tags = $derived(structured?.categories ?? []);
  // The service list is read only for a saved username; until then, or if it fails, that stays plain text.
  const hasUsername = $derived(links.some(point => (point.address_kind === 'social' || point.address_kind === 'username') && point.service_slug && !webLink(point)));
  let services = $state.raw<CommunicationService[]>([]);
  $effect(() => {
    if (!hasUsername) return;
    const abort = new AbortController();
    void listCommunicationServices(undefined, { ...client, signal: abort.signal })
      .then(response => { services = response.data?.services ?? []; }, () => undefined);
    return () => abort.abort();
  });
  const canWrite = $derived(profile.canWriteProfile);

  let factsRow = $state<HTMLDivElement>();
  let tagsRow = $state<HTMLDivElement>();
  let addingLink = $state(false);
  let addingTags = $state(false);
  // A field stays enabled during its own save, so it keeps focus.
  let linkSaving = $state(false);
  let tagsSaving = $state(false);
  // InlineRename closes after a save; a new key puts an empty field back.
  let tagField = $state(0);
  let tagsAccepted = false;

  const addLinkButton = () => factsRow?.querySelector<HTMLElement>('.add');
  const addTagButton = () => tagsRow?.querySelector<HTMLElement>('.add');

  async function copyLink(text: string): Promise<void> {
    onAnnounce?.((await copyToClipboard(text)) ? 'Copied' : "Couldn't copy.");
  }

  async function addLink(text: string): Promise<string | false | void> {
    const url = webLink(text);
    if (!url) return 'Enter a web address, such as example.com/avery.';
    const key = linkKey(url);
    if (links.some(point => { const saved = profileLink(point, services); return saved && linkKey(saved) === key; })) return 'This person already has that link.';
    linkSaving = true;
    try {
      if (!await save(() => profile.patchProfile({ contact_points: { add: [linkPoint(url)] } }))) return false;
    } finally { linkSaving = false; }
  }

  async function removeLink(point: PersonContactPoint, index: number): Promise<void> {
    if (!await save(() => profile.patchProfile({ contact_points: { supersede: [point.envelope.id] } }))) return;
    await focusAfterRemove(factsRow, '.link-menu', index, addLinkButton);
  }

  async function addTags(text: string): Promise<false | void> {
    const added = newTags(text, tags);
    if (added.length) {
      tagsSaving = true;
      try {
        if (!await save(() => profile.patchProfile({ categories: { add: added.map(tag => ({ original_value: tag, envelope: { source: 'user' } })) } }))) return false;
      } finally { tagsSaving = false; }
    }
    tagsAccepted = true;
  }

  function closeTags(): void {
    if (!tagsAccepted) { addingTags = false; return; }
    tagsAccepted = false;
    tagField += 1;
  }

  async function removeTag(id: number, index: number): Promise<void> {
    if (!await save(() => profile.patchProfile({ categories: { supersede: [id] } }))) return;
    await focusAfterRemove(tagsRow, '[aria-label="Tags"] .kit-chip__trailing button', index, addTagButton);
  }
</script>

<div class="facts" bind:this={factsRow}>
  {#if place}<span class="fact">{place}</span>{/if}
  {#if time}<span class="fact"><time>{time}</time></span>{/if}
  {#each links as point, index (point.envelope.id)}
    {@const url = profileLink(point, services)}
    <!-- A username with no page is told apart by its service and scope. -->
    {@const address = url ? linkKey(url) : [point.service_slug, point.scope_value, point.original_value].filter(Boolean).join(' ')}
    {@const options = `Link options for ${address}`}
    <!-- Two links that would read the same, such as one username on two sites, show their addresses instead. -->
    {@const text = texts.indexOf(texts[index]) !== texts.lastIndexOf(texts[index]) ? address : texts[index]}
    <span class="fact">
      {#if url}
        <a href={url.href} target="_blank" rel="noopener noreferrer" title={url.href}>{text}<ArrowUpRight size={12} aria-hidden="true" /></a>
      {:else}
        <span>{text}</span>
      {/if}
      <Menu align="start">
        <MenuTrigger ariaLabel={options}>
          {#snippet child({ attachment })}
            <!-- kit-ui-check-ignore: a narrow target beside its link on the 18 text line; IconButton is 28 square. -->
            <button class="link-menu kit-control-states" type="button" aria-label={options} title="Link options" {@attach attachment}><ChevronDown size={14} aria-hidden="true" /></button>
          {/snippet}
        </MenuTrigger>
        <MenuContent ariaLabel={options}>
          <MenuItem textValue="Copy link" onselect={() => void copyLink(url?.href ?? point.original_value)}>Copy link</MenuItem>
          <MenuItem textValue="Remove link" tone="danger" disabled={!canWrite} onselect={() => void removeLink(point, index)}>Remove link</MenuItem>
        </MenuContent>
      </Menu>
    </span>
  {/each}
  <span class="fact">
    {#if addingLink}
      <span class="field"><InlineRename name="" ariaLabel="Paste a link" disabled={!linkSaving && !canWrite} onsave={addLink} onclose={() => addingLink = false} returnFocus={addLinkButton} /></span>
    {:else}
      <button class="add kit-control-states" type="button" disabled={!canWrite} onclick={() => addingLink = true}>+ link</button>
    {/if}
  </span>
</div>
<div class="chip-blocks">
  <div class="tags" bind:this={tagsRow}>
    <ChipStack items={tags} maxVisible={8} size="sm" ariaLabel="Tags" key={tag => tag.envelope.id}>
      {#snippet chip(tag, index)}
        <Chip size="sm" tone="neutral" uppercase={false}>
          {tag.original_value}
          {#snippet trailing()}
            <IconButton size="sm" ariaLabel={`Remove tag ${tag.original_value}`} ariaDisabled={!canWrite} onclick={() => void removeTag(tag.envelope.id, index)}><X size={12} aria-hidden="true" /></IconButton>
          {/snippet}
        </Chip>
      {/snippet}
    </ChipStack>
    {#if addingTags}
      <span class="field">{#key tagField}<InlineRename name="" ariaLabel="Add tags" disabled={!tagsSaving && !canWrite} onsave={addTags} onclose={closeTags} returnFocus={addTagButton} />{/key}</span>
    {:else}
      <button class="add kit-control-states" type="button" disabled={!canWrite} onclick={() => addingTags = true}>+ tag</button>
    {/if}
  </div>
  {#if profile.person}<div class="tags"><PersonGroups {client} person={profile.person} /></div>{/if}
</div>

<style>
  /* Place · time · links · + link, on the 18 Meta line, wrapping. Each item's dot sits in the 16 gap before it, so the
   * one before a line's first item falls outside the row and is clipped. The row's 6 of padding keeps focus rings whole. */
  .facts { display: flex; align-self: stretch; flex-wrap: wrap; align-items: center; gap: var(--space-1) var(--space-6); margin-top: var(--space-tight); margin-inline: calc(-1 * var(--space-3)); padding-inline: var(--space-3); overflow-x: clip; color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .fact { position: relative; display: inline-flex; min-width: 0; max-width: 100%; align-items: center; overflow-wrap: anywhere; }
  .fact::before { content: '·'; position: absolute; right: 100%; width: var(--space-6); text-align: center; pointer-events: none; }
  /* On touch the rows stay 24 apart, so that one row's 24-high targets don't overlap the next's. */
  @media (hover: none), (pointer: coarse) {
    .facts { row-gap: var(--space-3); }
  }
  time { white-space: nowrap; }
  a { display: inline-flex; min-width: 0; align-items: center; gap: var(--space-1); }
  /* The global halves reach PersonGroups' + group, which styles itself like + tag. */
  button, .tags :global(.add) { border: 0; background: none; color: var(--text-muted); font: inherit; cursor: pointer; }
  /* Both are 24-high targets that leave the line 18 high. The menu's chevron sits close to its link, and its spare
   * width doesn't widen the gap after it. */
  .link-menu { display: inline-flex; width: 18px; height: 24px; flex: none; align-items: center; justify-content: center; margin-block: calc(-1 * var(--space-2)); margin-right: calc(-1 * var(--space-2)); padding: 0; border-radius: var(--radius-sm); }
  .add, .tags :global(.add) { min-height: 24px; margin-block: calc(-1 * var(--space-2)); padding: 0; white-space: nowrap; }
  button:hover:not(:disabled), .tags :global(.add:hover:not([aria-disabled='true'])) { color: var(--text-primary); }
  .add:hover:not(:disabled), .tags :global(.add:hover:not([aria-disabled='true'])) { text-decoration: underline; }
  button:disabled, .tags :global(.add[aria-disabled='true']) { cursor: default; }
  /* The tags with + tag and the groups with + group are two blocks, side by side when both fit and else each on its own
   * row. Each wraps its own chips. */
  .chip-blocks { display: flex; max-width: 100%; flex-wrap: wrap; gap: var(--space-group) var(--space-6); margin-top: var(--space-group); }
  .tags { display: flex; min-width: 0; max-width: 100%; flex-wrap: wrap; align-items: center; gap: var(--space-group); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .tags :global(.kit-chip-stack) { display: contents; }
  .field { display: flex; width: min(100%, 18rem); }
  /* The tag block is as wide as what it holds, so a percentage width would shrink an empty block's field. */
  .tags .field { width: 18rem; max-width: 100%; }
</style>
