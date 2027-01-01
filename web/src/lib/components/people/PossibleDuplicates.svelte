<script lang="ts">
  import { Button, EmptyState, overlayScrollbars, SegmentedControl } from '@kenn-io/kit-ui';

  import { tick, untrack } from 'svelte';
  import type { IdentityMatchCandidate } from '../../api/generated/models';
  import { IDENTITY_REVIEW_PAGE_LIMIT, type DirectoryReviewController } from '../../directory/review-controller.svelte';
  import { endpointKey, groupByTier, summaryName, TIER_LABEL } from '../../people/duplicates';
  import { identityBasisLabel } from '../../relationships/identity-chip';
  import { formatRelativeTime } from '../../util/format';
  import SplitPane from '../layout/SplitPane.svelte';
  import DuplicateCompare from './DuplicateCompare.svelte';

  interface Props {
    controller: DirectoryReviewController;
    narrow: boolean;
    onOpenPerson: (personID: number) => void;
  }

  let { controller, narrow, onOpenPerson }: Props = $props();
  let root = $state<HTMLElement>();
  const history = $derived(controller.history);
  const shown = $derived(controller.shown);
  const paged = $derived(controller.hasPreviousPage || controller.hasNextPage);
  const groups = $derived(history ? [{ tier: undefined, rows: shown }] : groupByTier(shown));

  $effect(() => { void controller.rows; untrack(() => controller.requestSummaries()); });
  $effect(() => {
    const wide = !narrow;
    untrack(() => controller.setWide(wide));
    return () => controller.setWide(false);
  });
  $effect(() => {
    const focus = controller.focus;
    // A request made before this view was mounted is spent.
    if (!focus || focus === spent) return;
    spent = focus;
    const target = focus.on === 'merge' ? '.compare .merge button' : '[data-pair-heading]';
    void tick().then(() => root?.querySelector<HTMLElement>(target)?.focus());
  });
  // J and K keep the open row in view, and take the list's focus with them.
  $effect(() => {
    const id = controller.selected?.id;
    void tick().then(() => {
      const row = root?.querySelector<HTMLElement>(`[data-row="${id}"]`);
      row?.scrollIntoView?.({ block: 'nearest' });
      if (row && document.activeElement?.closest('[data-row]')) row.focus();
    });
  });
  let spent = untrack(() => controller.focus);

  async function open(candidate: IdentityMatchCandidate): Promise<void> {
    if (candidate.id !== controller.selected?.id) void controller.openPair(candidate);
    if (narrow) controller.focus = { on: 'heading' };
  }

  async function back(): Promise<void> {
    const id = controller.selected?.id;
    void controller.openPair();
    await tick();
    root?.querySelector<HTMLElement>(`[data-row="${id}"]`)?.focus();
  }

  const decidedLabel = (row: IdentityMatchCandidate) =>
    `${row.application_pending ? 'Merge pending' : row.state === 'rejected' ? 'Kept separate' : 'Merged'} · ${formatRelativeTime(row.decided_at ?? row.updated_at)}`;
</script>

{#snippet list()}
  <div class="list">
    <div class="toolbar">
      <SegmentedControl
        ariaLabel="Show"
        value={history ? 'history' : 'waiting'}
        disabled={controller.submitting}
        options={[
          { value: 'waiting', label: 'To review' },
          { value: 'history', label: 'History' },
        ]}
        onchange={(value) => controller.setIdentityState(value === 'history' ? 'accepted' : 'candidate')}
      />
    </div>
    <div class="rows" {@attach overlayScrollbars()}>
      {#if controller.error}
        <EmptyState title={controller.error}><Button label="Retry" disabled={controller.submitting} onclick={() => void controller.retryPage()} /></EmptyState>
      {:else if controller.loading && controller.rows.length === 0}
        <p class="status" role="status">Loading…</p>
      {:else if shown.length === 0}
        <EmptyState title={history ? 'Nothing decided yet' : paged ? 'No more pairs on this page' : 'No possible duplicates'} />
      {:else}
        {#each groups as group (group.tier)}
          {#if group.tier}<h2>{TIER_LABEL[group.tier]} ({group.rows.length}{paged ? ' on this page' : ''})</h2>{/if}
          <ul>
            {#each group.rows as row (row.id)}
              <li>
                <!-- kit-ui-check-ignore: a multi-line list row, which the kit Button's single line cannot hold. -->
                <button type="button" class="row" data-row={row.id} aria-current={controller.selected?.id === row.id || undefined} onclick={() => void open(row)}>
                  <span class="name">{summaryName(controller.summaries.get(endpointKey(row, 'left')))}</span>
                  <span class="name">{summaryName(controller.summaries.get(endpointKey(row, 'right')))}</span>
                  <span class="detail">{row.review?.reason ?? identityBasisLabel(row.basis).replace(/^./, letter => letter.toUpperCase())}</span>
                  {#if history}<span class="detail">{decidedLabel(row)}</span>
                  {:else if row.review?.cautions.length}<span class="cautions">{row.review.cautions.join(' · ')}</span>{/if}
                </button>
              </li>
            {/each}
          </ul>
        {/each}
      {/if}
    </div>
    {#if paged}
      <nav aria-label="Duplicate pages">
        <Button label="Previous" size="sm" disabled={controller.submitting || !controller.hasPreviousPage} onclick={() => void controller.loadPreviousPage()} />
        <span>Page {Math.ceil(controller.offset / IDENTITY_REVIEW_PAGE_LIMIT) + 1}</span>
        <Button label="Next" size="sm" disabled={controller.submitting || !controller.hasNextPage} onclick={() => void controller.loadNextPage()} />
      </nav>
    {/if}
  </div>
{/snippet}

{#snippet pane()}
  {#if controller.selected}
    {#key controller.selected.id}
      <DuplicateCompare {controller} candidate={controller.selected} {narrow} {onOpenPerson} onBack={() => void back()} />
    {/key}
  {/if}
{/snippet}

<div class="duplicates" bind:this={root}>
  {#if controller.decisionError || controller.status || controller.pageError}
    <div class="messages">
      {#if controller.decisionError}<p role="alert">{controller.decisionError}</p>{/if}
      {#if controller.status}<p role="status">{controller.status}</p>{/if}
      {#if controller.pageError}<p role="alert">{controller.pageError} <Button label="Retry page" size="sm" disabled={controller.submitting} onclick={() => void controller.retryPage()} /></p>{/if}
    </div>
  {/if}
  <div class="body">
    {#if narrow}
      {#if controller.selected}{@render pane()}{:else}{@render list()}{/if}
    {:else}
      <SplitPane ariaLabel="Resize possible duplicates list" storageKey="msgvault.people.duplicates-pane.size" initialSize={380} minPrimary={300} maxPrimary={480}>
        {#snippet primary()}{@render list()}{/snippet}{#snippet secondary()}{@render pane()}{/snippet}
      </SplitPane>
    {/if}
  </div>
</div>

<style>
  .duplicates, .list { display: flex; min-width: 0; min-height: 0; flex: 1; flex-direction: column; }
  .list { height: 100%; }
  .body { display: flex; min-height: 0; flex: 1; border-top: 1px solid var(--border-muted); }
  .body > :global(*) { min-width: 0; flex: 1; }
  .messages { display: flex; flex-direction: column; gap: var(--space-2); padding: 0 var(--page-gutter) var(--field-gap); color: var(--text-secondary); font-size: var(--font-size-sm); }
  .messages p { margin: 0; }
  .messages [role="alert"] { color: var(--status-warning-ink); }
  .toolbar { display: flex; padding: var(--pane-pad-y) var(--pane-pad-x); border-bottom: 1px solid var(--border-muted); }
  .rows { min-height: 0; flex: 1; overflow: auto; }
  h2 { margin: 0; padding: var(--field-gap) var(--pane-pad-x) var(--space-2); color: var(--text-muted); font-size: var(--font-size-xs); font-weight: var(--font-weight-medium, 500); }
  ul { margin: 0; padding: 0; list-style: none; }
  li { border-bottom: 1px solid var(--border-muted); }
  .row { display: flex; width: 100%; flex-direction: column; padding: var(--control-gap) var(--pane-pad-x); border: 0; border-radius: 0; background: none; box-shadow: inset 2px 0 0 transparent; color: inherit; font: inherit; text-align: left; cursor: pointer; }
  .row:hover { background: var(--bg-surface-hover); }
  .row[aria-current] { border-start-start-radius: 0; border-end-start-radius: 0; background: var(--selected-list-bg); box-shadow: inset 2px 0 0 var(--accent-blue); }
  .row:focus-visible { outline-offset: -2px; }
  .name { overflow: hidden; color: var(--text-primary); font-size: var(--type-body-size); line-height: var(--type-body-line); font-weight: var(--font-weight-medium, 500); text-overflow: ellipsis; white-space: nowrap; }
  .detail { color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .cautions { color: var(--status-warning-ink); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .status { margin: 0; padding: var(--pane-pad-y) var(--pane-pad-x); color: var(--text-muted); font-size: var(--font-size-sm); }
  nav { display: flex; align-items: center; justify-content: space-between; gap: var(--control-gap); padding: var(--space-3) var(--pane-pad-x); border-top: 1px solid var(--border-muted); color: var(--text-muted); font-size: var(--font-size-xs); }
</style>
