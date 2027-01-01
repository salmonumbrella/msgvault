<script lang="ts">
  import { Button, ConfirmDialog, Disclosure, Menu, MenuContent, MenuItem, MenuTrigger, Spinner } from '@kenn-io/kit-ui';
  import ChevronDown from '@lucide/svelte/icons/chevron-down';
  import { onDestroy, tick, untrack } from 'svelte';
  import type { APIClient } from '../../api/client';
  import type { Citation, PersonResearchAttempt, PersonResearchFinding, PersonResearchTakeBack } from '../../api/generated/models';
  import type { DirectoryProfileController } from '../../directory/profile-controller.svelte';
  import { ResearchController } from '../../people/research-controller.svelte';
  import { formatShortDate, formatShortDateTime } from '../../util/format';
  import EmptyLine from '../common/EmptyLine.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import DetailRow from './DetailRow.svelte';
  import DetailSection from './DetailSection.svelte';

  interface Props {
    client: APIClient;
    personID: number;
    refreshKey?: unknown;
    profile?: DirectoryProfileController | null;
    onChanged: () => void;
    onAnnounce?: (message: string) => void;
    onSetUp?: () => void;
    onAddJob?: () => void;
    onAddWebsite?: () => void;
  }

  let { client, personID, refreshKey, profile, onChanged, onAnnounce = () => undefined, onSetUp, onAddJob, onAddWebsite }: Props = $props();
  const controller = new ResearchController(untrack(() => client), () => onChanged());
  let root = $state<HTMLElement>();
  let saving = $state<number>();
  let starting = $state(false);
  let loadingOlder = $state(false);
  let takingBack = $state.raw<PersonResearchAttempt>();
  let revealed = $state<Record<string, boolean>>({});

  $effect(() => {
    const id = personID; refreshKey;
    untrack(() => void controller.setPerson(id));
  });
  onDestroy(() => controller.destroy());

  const data = $derived(controller.data);
  const attempts = $derived(data?.attempts ?? []);
  const latest = $derived(attempts[0]);
  const older = $derived(attempts.slice(1));
  const off = $derived(!data?.enrichment_enabled);
  const providers = $derived(data?.providers ?? []);
  const consented = $derived(providers.filter(provider => provider.consent));
  // Consent instructions for a second provider matter only when none can start.
  const notices = $derived((consented.length ? consented : providers).filter(provider => provider.notice && !provider.waiting));
  // A waiting lookup keeps its own row unless the newest lookup already shows it.
  const waiting = $derived(providers.filter(provider => provider.waiting
    && !(latest && unfinished(latest) && latest.attempt.profile_fingerprint === provider.fingerprint)));
  const startLabel = $derived(attempts.length ? 'Look up again' : 'Look up');
  const editable = $derived(!!profile?.canWriteProfile && profile.draft === null);
  const points = $derived(profile?.structuredProfile?.contact_points);

  function unfinished(item: PersonResearchAttempt): boolean {
    return ['queued', 'starting', 'pending', 'retry_wait'].includes(item.attempt.state);
  }

  function outcomeText(item: PersonResearchAttempt): string {
    if (item.outcome !== 'Found') return item.outcome;
    const count = item.findings.length;
    return count ? `Found ${count} ${count === 1 ? 'detail' : 'details'}` : 'No details found';
  }

  function needsMore(item: PersonResearchAttempt): boolean {
    return (item.outcome === 'Found' && !item.findings.length)
      || ['missing_identity', 'identity_rejected'].includes(item.attempt.failure_class ?? '');
  }

  function menu(item: PersonResearchAttempt) {
    return item.attempt.state === 'succeeded' && !item.attempt.taken_back_at
      ? [{ label: 'Not this person…', disabled: controller.pending, onselect: () => { takingBack = item; } }] : [];
  }

  function sensitive(finding: PersonResearchFinding): boolean {
    return finding.target_kind === 'attribute'
      && (profile?.definitions.find(definition => definition.universal_id === finding.target_key)?.is_sensitive ?? true);
  }

  function note(item: PersonResearchAttempt, finding: PersonResearchFinding, noneSaved: boolean): string {
    const saved = finding.action !== 'applied' ? (noneSaved ? '' : 'Not saved from this lookup')
      : finding.still_current ? 'Saved'
      : item.attempt.taken_back_at ? 'Was saved' : 'Saved at the time, updated since';
    const numbers = finding.citation_ids.map(id => item.citations.findIndex(citation => citation.id === id) + 1).filter(Boolean);
    const sources = numbers.length ? `${numbers.length === 1 ? 'Source' : 'Sources'} ${numbers.join(', ')}` : '';
    return [saved, sources].filter(Boolean).join(' · ');
  }

  function site(citation: Citation): string {
    return [...new Set([citation.publisher, URL.parse(citation.canonical_url)?.host])].filter(Boolean).join(' · ');
  }

  function otherPages(item: PersonResearchAttempt): string[] {
    const cited = new Set(item.citations.map(citation => citation.canonical_url));
    return [...new Set(item.sources.filter(source => source.outcome !== 'cited' && !cited.has(source.canonical_url))
      .map(source => source.canonical_url))];
  }

  function takeBackSentence({ removed, kept }: PersonResearchTakeBack): string {
    return [removed.length && `Removed: ${removed.join(', ')}.`, kept.length && `Kept, because you changed them: ${kept.join(', ')}.`]
      .filter(Boolean).join(' ') || "Nothing was removed: no saved detail came only from this lookup.";
  }

  // A finished action can remove the control that had focus.
  async function keepFocus(preferred?: HTMLElement | null): Promise<void> {
    await tick();
    if (document.activeElement && document.activeElement !== document.body) return;
    const target = preferred?.isConnected ? preferred
      : root?.querySelector<HTMLElement>('header button:not(:disabled)') ?? root?.querySelector<HTMLElement>('.research');
    target?.focus();
  }

  async function lookUp(fingerprint: string, track = false): Promise<void> {
    starting = true;
    await (track ? controller.trackAndStart() : controller.start(fingerprint));
    starting = false;
    if (!controller.actionError && !controller.needsTracking
      && providers.some(provider => provider.fingerprint === fingerprint && provider.waiting)) onAnnounce('Lookup started.');
    await keepFocus();
  }

  async function saveLink(event: MouseEvent, citation: Citation): Promise<void> {
    const link = (event.currentTarget as HTMLElement).closest('.detail-row')?.querySelector('a');
    saving = citation.id;
    await controller.saveLink(citation);
    saving = undefined;
    if (!controller.actionError && controller.isSaved(citation)) onAnnounce('Saved as a link.');
    await keepFocus(link);
  }

  async function takeBack(): Promise<void> {
    if (!takingBack) return;
    await controller.takeBack(takingBack.attempt.id);
    takingBack = undefined;
    if (controller.takeBackResult) onAnnounce(takeBackSentence(controller.takeBackResult));
    await keepFocus();
  }

  async function showOlder(): Promise<void> {
    loadingOlder = true;
    await controller.showOlder();
    loadingOlder = false;
    await keepFocus();
  }

  async function retry(): Promise<void> {
    await controller.refresh();
    await keepFocus();
  }
</script>

{#snippet control()}
  {#if data}
    {#if consented.length > 1}
      <Menu align="end">
        <MenuTrigger disabled={off || controller.pending || consented.every(provider => provider.waiting)}>{startLabel}<ChevronDown size={14} aria-hidden="true" /></MenuTrigger>
        <MenuContent ariaLabel="Lookup providers">
          {#each consented as provider (provider.fingerprint)}
            <MenuItem disabled={provider.waiting} onselect={() => void lookUp(provider.fingerprint)}>{provider.name}</MenuItem>
          {/each}
        </MenuContent>
      </Menu>
    {:else}
      <Button size="sm" label={startLabel} busy={starting} busyLabel="Starting the lookup" focusableWhenDisabled
        disabled={off || controller.pending || !consented.length || consented[0]!.waiting}
        onclick={() => void lookUp(consented[0]!.fingerprint)} />
    {/if}
  {/if}
{/snippet}

{#snippet outcome(item: PersonResearchAttempt)}
  {#if unfinished(item) && providers.some(provider => provider.waiting && provider.fingerprint === item.attempt.profile_fingerprint)}<span class="spinner" aria-hidden="true"><Spinner size={14} /></span>{/if}{outcomeText(item)}
{/snippet}

{#snippet lookup(item: PersonResearchAttempt)}
  {@const noneSaved = item.findings.length > 0 && item.findings.every(finding => finding.action !== 'applied')}
  {@const pages = otherPages(item)}
  {#if noneSaved}<p class="muted">Nothing was saved from this lookup. Details are saved only when other evidence, such as your mail, supports them.</p>{/if}
  {#if item.findings.length}
    <div class="rows">
      {#each item.findings as finding (finding.decision_key)}
        {@const guarded = sensitive(finding)}
        {@const shown = !guarded || revealed[finding.decision_key]}
        <DetailRow label={finding.label} description={note(item, finding, noneSaved)}>
          {#if shown}{finding.value}{:else}<span class="muted">Hidden</span>{/if}
          {#snippet actions()}
            {#if guarded}<Button class="text-action" size="sm" label={shown ? 'Hide' : 'Show'} ariaLabel={`${shown ? 'Hide' : 'Show'} ${finding.label}`}
              onclick={() => { revealed[finding.decision_key] = !shown; }} />{/if}
          {/snippet}
        </DetailRow>
      {/each}
    </div>
  {/if}
  {#if item.citations.length}
    <h4>Sources ({item.citations.length})</h4>
    {#if !off && item.citations.some(citation => !controller.isSaved(citation, points))}<p class="muted">Saving a link cancels a waiting lookup and can start another paid one.</p>{/if}
    <div class="rows">
      {#each item.citations as citation, index (citation.id)}
        {@const title = citation.title || citation.canonical_url}
        <DetailRow description={site(citation)}>
          {index + 1}. <a class:address={/^https?:\/\//.test(title)} href={citation.canonical_url} target="_blank" rel="noreferrer">{title}</a>
          {#snippet actions()}
            {#if controller.isSaved(citation, points)}<span class="muted">Saved as a link</span>
            {:else}<Button class="text-action" size="sm" label="Save as link" ariaLabel={`Save as link: ${title}`} busy={saving === citation.id} busyLabel="Saving the link" disabled={controller.pending} focusableWhenDisabled
              onclick={(event) => void saveLink(event, citation)} />{/if}
          {/snippet}
        </DetailRow>
      {/each}
    </div>
  {:else if item.outcome === 'Found' && item.findings.length && !item.sources.length}
    <p class="muted">The provider didn't say which pages it used.</p>
  {/if}
  {#if pages.length}
    <Disclosure variant="plain" class="fold" title={`Other pages checked (${pages.length})`}>
      <ul>{#each pages as url (url)}<li><a href={url} target="_blank" rel="noreferrer">{url}</a></li>{/each}</ul>
    </Disclosure>
  {/if}
{/snippet}

{#snippet olderLookups()}
  <div class="rows">
    {#each older as item (item.attempt.id)}
      {#snippet fold()}<div class="lookup older">{@render lookup(item)}</div>{/snippet}
      <DetailRow actionLabel={`lookup of ${formatShortDateTime(item.attempt.created_at)}`} menu={menu(item)}
        description={`${formatShortDateTime(item.attempt.created_at)} · ${item.provider}`}
        details={item.findings.length || item.citations.length || item.sources.length ? fold : undefined}>
        {@render outcome(item)}
      </DetailRow>
    {/each}
  </div>
  {#if controller.hasMore || loadingOlder}
    <div class="buttons"><Button size="sm" label="Show older" busy={loadingOlder} onclick={() => void showOlder()} /></div>
  {/if}
{/snippet}

<div bind:this={root}>
  <DetailSection title="Research" {control}
    summary={latest ? `${formatShortDateTime(latest.attempt.created_at)} · ${latest.provider}` : undefined}
    history={older.length ? olderLookups : undefined}
    historyLabel={`${older.length}${controller.hasMore ? '+' : ''} older ${older.length === 1 ? 'lookup' : 'lookups'}`}>
    <div class="research" tabindex="-1">
      {#if controller.error}<InlineNotice message={controller.error} actionLabel="Retry" onaction={() => void retry()} />{/if}
      {#if !data}
        {#if !controller.error}<p class="muted" role="status">Loading lookups…</p>{/if}
      {:else}
        {#if off}<EmptyLine message="Web lookups are off." onsetup={onSetUp} setupLabel="Set up web lookups" />
        {:else if !providers.length}<EmptyLine message="No lookup provider is ready. Check the provider's setup, then restart msgvault." onsetup={onSetUp} setupLabel="Set up web lookups" />
        {/if}
        {#each notices as provider (provider.fingerprint)}
          <p class="muted">{providers.length > 1 ? `${provider.name}: ` : ''}{provider.notice}</p>
        {/each}
        {#if controller.needsTracking}
          <InlineNotice tone="warning" message="msgvault looks up only people it keeps updated. Turning that on also allows scheduled lookups and, if set up, AI updates from your messages. Both can cost money.">
            <div class="buttons"><Button size="sm" label="Keep updated and look up" onclick={() => void lookUp(controller.needsTracking!, true)} /></div>
          </InlineNotice>
        {/if}
        {#if controller.actionError}<InlineNotice message={controller.actionError} />{/if}
        {#if controller.takeBackResult}<p class="muted">{takeBackSentence(controller.takeBackResult)}</p>{/if}
        {#if waiting.length}
          <div class="rows">
            {#each waiting as provider (provider.fingerprint)}
              <DetailRow>
                <!-- The notice sits in the text column, not under the spinner. -->
                <div class="pending"><span class="spinner" aria-hidden="true"><Spinner size={14} /></span><div>
                  {provider.name} · {attempts.find(item => unfinished(item) && item.attempt.profile_fingerprint === provider.fingerprint)?.outcome ?? 'Waiting to start'}
                  {#if provider.notice}<p class="muted">{provider.notice}</p>{/if}
                </div></div>
              </DetailRow>
            {/each}
          </div>
        {/if}
        {#if latest}
          <div class="lookup">
            <DetailRow actionLabel={`lookup of ${formatShortDateTime(latest.attempt.created_at)}`} menu={menu(latest)}>
              {@render outcome(latest)}
            </DetailRow>
            {#if needsMore(latest) && !latest.attempt.taken_back_at}
              <p class="muted">A current employer or a profile link helps the next lookup.</p>
              <div class="buttons">
                {#if onAddJob}<Button size="sm" label="Add job" disabled={!editable} onclick={onAddJob} />{/if}
                {#if onAddWebsite}<Button size="sm" label="Add website" disabled={!editable} onclick={onAddWebsite} />{/if}
              </div>
            {/if}
            {@render lookup(latest)}
          </div>
        {:else if !waiting.length}
          <EmptyLine message="No lookups yet" />
        {/if}
      {/if}
    </div>
  </DetailSection>
</div>

<ConfirmDialog
  open={!!takingBack}
  title={takingBack ? `Take back the lookup of ${formatShortDate(takingBack.attempt.created_at)}?` : ''}
  message="Values saved only because of this lookup are removed. Values you edited stay. Later lookups can still run and cost money."
  hint="Do this before you merge this person into someone else: a merge deletes lookups you haven't taken back."
  confirmLabel="Take back lookup"
  busyLabel="Taking back…"
  busy={controller.pending}
  onconfirm={() => void takeBack()}
  oncancel={() => (takingBack = undefined)}
/>

<style>
  .research, .lookup { display: grid; min-width: 0; gap: var(--space-group); }
  .rows { display: grid; min-width: 0; }
  /* An opened older lookup ends at its own row's divider, not at a second one above it. */
  .older > .rows:last-child > :global(.detail-row:last-child) { box-shadow: none; }
  /* Rows pad themselves; text or buttons need the same room before the older lookups. */
  .research:not(:last-child) > .lookup > :is(p, .buttons):last-child { margin-bottom: var(--row-pad-y); }
  .buttons { display: flex; flex-wrap: wrap; gap: var(--control-gap); }
  .spinner { display: inline-flex; margin-right: var(--space-group); vertical-align: middle; }
  .pending { display: flex; align-items: flex-start; }
  .pending .spinner { align-items: center; height: var(--type-body-line); }
  h4, p, ul { margin: 0; }
  h4 { color: var(--text-muted); font-size: var(--type-heading-size); font-weight: 500; line-height: var(--type-heading-line); }
  .muted { color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); overflow-wrap: anywhere; }
  ul { padding: 0; list-style: none; font-size: var(--type-meta-size); line-height: var(--type-meta-line); overflow-wrap: anywhere; }
  a { color: var(--link-ink); }
  /* A title that is an address starts beside its number instead of wrapping whole to the next line. */
  .address { word-break: break-all; }
</style>
