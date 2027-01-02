<script lang="ts">
  import { Button, Chip, Disclosure, formatShortcutKeys, KbdBadge, overlayScrollbars, RadioGroup } from '@kenn-io/kit-ui';

  import { tick, untrack } from 'svelte';
  import type { IdentityMatchCandidate } from '../../api/generated/models';
  import type { DirectoryReviewController } from '../../directory/review-controller.svelte';
  import { personName } from '../../directory/person-merge';
  import { comparisonRows, decidedLabel, endpointKey, reasonLabel, mergeOutcomeLines, savedID, summaryName, TIER_LABEL, tierOf } from '../../people/duplicates';
  import { formatRelativeTime, messageCount } from '../../util/format';
  import IdentityAvatar from '../common/IdentityAvatar.svelte';
  import IdentityCandidateCard from '../directory/IdentityCandidateCard.svelte';

  interface Props {
    controller: DirectoryReviewController;
    candidate: IdentityMatchCandidate;
    narrow: boolean;
    onOpenPerson: (personID: number) => void;
    onBack: () => void;
  }

  let { controller, candidate, narrow, onOpenPerson, onBack }: Props = $props();

  const SIDES = ['left', 'right'] as const;
  const TONES = { very_likely: 'success', likely: 'info', check_carefully: 'warning' } as const;
  const history = $derived(controller.history);
  const tier = $derived(tierOf(candidate));
  const sides = $derived(SIDES.map(which => {
    const data = controller.side(which);
    const id = savedID(candidate, which);
    const key = endpointKey(candidate, which);
    const name = data && data !== 'failed' && 'person' in data ? personName(data.person) : summaryName(controller.summaries.get(key));
    return { which, data, id, key, name };
  }));
  /** Both senders can already be one person, as after a merge whose pair was never recorded. */
  const onePerson = $derived(!history && sides[0]!.id && sides[0]!.id === sides[1]!.id ? sides[0]!.name : '');
  const loading = $derived(sides.some(side => !side.data));
  const rows = $derived(comparisonRows(sides[0]!.data, sides[1]!.data));
  const different = $derived(rows.filter(row => !row.same));
  const same = $derived(rows.filter(row => row.same));
  const merge = $derived(!history && candidate.blocker === 'person_merge_required' ? controller.merge : undefined);
  const mergeLabel = $derived(merge ? `Merge into ${choice(sides.findIndex(side => side.id === merge.survivor.person.id))}` : 'Merge');

  let mergeSlot = $state<HTMLElement>();
  const mergeable = $derived(controller.canMerge);
  let regain = false;
  // A browser drops a disabled button's focus, which would leave an armed merge's Enter doing nothing.
  $effect.pre(() => {
    const enabled = mergeable;
    untrack(() => {
      const button = mergeSlot?.querySelector('button');
      if (!enabled) regain = controller.armed && document.activeElement === button;
      else if (regain) {
        regain = false;
        void tick().then(() => { if (controller.armed && document.activeElement === document.body) button?.focus(); });
      }
    });
  });

  /** Two people with one name need more to tell the choices apart; the ID goes first so a clipped button keeps it. */
  function choice(index: number): string {
    const side = sides[index]!;
    const tell = [side.id && `Person ${side.id}`, candidate.review?.[side.which].detail].filter(Boolean).join(', ');
    return side.name === sides[1 - index]!.name && tell ? `${side.name} (${tell})` : side.name;
  }

  /** Why a pair can't merge as it stands. */
  function blockerLine(blocker: string | undefined): string {
    if (!blocker || blocker === 'person_merge_required') return '';
    return "These two can't be merged here. You can still keep them separate.";
  }

  /** The next pair's button lands under the pointer, so only a multi-click's first click decides. */
  function decide(event: MouseEvent, decision: 'accept' | 'reject'): void {
    if (event.detail < 2) void controller.queueDecision(candidate, decision);
  }

  function holdEnter(event: KeyboardEvent): void {
    // A held Enter would click the next pair's button.
    if (event.repeat && event.key === 'Enter') event.preventDefault();
  }
</script>

{#snippet values(list: string[], label: string, name: string)}
  <div class="cell" role="group" aria-label={`${label}, ${name}`}>
    {#each list as value (value)}
      {@const at = value.indexOf('@')}
      <!-- A long address wraps before its @. -->
      <span>{#if at > 0}{value.slice(0, at)}<wbr />{value.slice(at)}{:else}{value}{/if}</span>
    {:else}<span class="none">—</span>{/each}
  </div>
{/snippet}

{#snippet comparison(list: typeof rows)}
  {#each list as row (row.key)}
    <div class="row">
      <h3>{row.label}</h3>
      <div class="columns">
        {@render values(row.left, row.label, choice(0))}
        {@render values(row.right, row.label, choice(1))}
      </div>
    </div>
  {/each}
{/snippet}

<article class="compare" aria-label={`${sides[0]!.name} and ${sides[1]!.name}`} id={`duplicate-${candidate.id}`}>
  <div class="scroll" {@attach overlayScrollbars()}>
    <div class="content">
      {#if narrow}<div><Button label="Back to list" surface="soft" size="sm" onclick={onBack} /></div>{/if}
      <!-- Outside the header so the names stay in view down to the decision. -->
      <h2 class="columns" tabindex="-1" data-pair-heading>
        {#each sides as side (side.which)}
          <span class="who">
            {#if side.data && side.data !== 'failed'}<IdentityAvatar label={side.name} seed={side.key} size={32} />{/if}
            {#if side.id && side.data && side.data !== 'failed'}
              <!-- kit-ui-check-ignore: the pair's heading is the name itself, opening that profile. -->
              <button type="button" class="name" onclick={() => onOpenPerson(side.id!)}>{side.name}</button>
            {:else}<span class="name">{side.name}</span>{/if}
          </span>
        {/each}
      </h2>
      <header>
        <div class="columns notes">
          {#each sides as side (side.which)}
            {@const summary = controller.summaries.get(side.key)}
            <div>
              {#if side.data === 'failed'}
                <p class="warning">{history ? 'These details are unavailable.' : "These details couldn't load."}</p>
                {#if !history}<Button label="Retry" size="sm" onclick={() => side.id ? controller.openPair(candidate) : controller.retrySummary(side.key)} />{/if}
              {:else if summary && summary !== 'failed' && summary.count !== undefined}
                <p>{messageCount(summary.count)}{summary.lastAt ? `, last ${formatRelativeTime(summary.lastAt)}` : ''}, across all linked contacts</p>
              {/if}
            </div>
          {/each}
        </div>
        <div class="verdict">
          {#if history}
            <Chip size="sm" tone="neutral" uppercase={false}>{decidedLabel(candidate)}</Chip>
          {:else if candidate.review}
            <Chip size="sm" tone={TONES[tier]} uppercase={false}>{TIER_LABEL[tier]}</Chip>
          {/if}
          <span>{reasonLabel(candidate)}{candidate.normalized_value ? `: ${candidate.normalized_value}` : ''}</span>
        </div>
        {#if candidate.review?.cautions.length}<p class="warning">{candidate.review.cautions.join(' · ')}</p>{/if}
        {#if onePerson}<p class="warning">Both already belong to {onePerson}. Merge only records the pair, linking the two senders. Keep separate adds no link; both stay with {onePerson}.</p>{/if}
        {#if !history && blockerLine(candidate.blocker)}<p class="warning">{blockerLine(candidate.blocker)}</p>{/if}
      </header>

      {#if loading}
        <p class="muted" role="status">Loading both people…</p>
      {:else}
        <section class="table" aria-label="Comparison">
          {@render comparison(different)}
          {#if same.length}
            <Disclosure variant="plain" title={`Same: ${same.map(row => row.label.toLowerCase()).join(', ')}`}>
              <div class="table">{@render comparison(same)}</div>
            </Disclosure>
          {/if}
        </section>
      {/if}

      {#if merge}
        <RadioGroup legend="Person to keep" value={String(controller.keeperID)}
          options={sides.map((side, index) => ({ value: String(side.id), label: choice(index) }))}
          onchange={value => controller.chooseKeeper(Number(value))} />
        <section class="outcome" aria-labelledby={`outcome-${candidate.id}`}>
          <h3 id={`outcome-${candidate.id}`}>After the merge</h3>
          <ul>{#each mergeOutcomeLines(merge.survivor, merge.absorbed) as line (line)}<li>{line}</li>{/each}</ul>
          {#if candidate.left_kind === 'participant' && candidate.right_kind === 'participant'}
            <p>After merging profiles, review the refreshed pair and choose Merge again to link the senders.</p>
          {/if}
          <p class="muted">You can undo for up to 8 seconds, until you decide another pair or leave this page. Closing this tab during Undo can interrupt the merge. You may be able to split them later from {personName(merge.survivor.person)}'s History, but not always.</p>
        </section>
      {/if}

      <Disclosure variant="plain" title="Evidence and notes">
        <div class="evidence">
          <IdentityCandidateCard {candidate} pending={controller.isDecisionPending(candidate.id)} />
          {#if !history}
            <label>Decision notes
              <textarea rows="3" value={controller.getDecisionDraft(candidate.id)} oninput={(event) => controller.setDecisionDraft(candidate.id, event.currentTarget.value)}></textarea>
              {#if candidate.blocker === 'person_merge_required'}<span class="muted">Notes are saved only with Keep separate.</span>{/if}
            </label>
          {/if}
        </div>
      </Disclosure>
    </div>
  </div>

  {#if !history}
    <!-- svelte-ignore a11y_no_noninteractive_element_interactions -- only stops a held Enter from repeating a button. -->
    <footer onkeydown={holdEnter}>
      <p class="armed" role="status">{controller.armed ? 'Check the differences, then press L again or Enter' : ''}</p>
      <div class="actions">
        <Button ariaLabel="Keep separate" disabled={controller.submitting} onclick={event => decide(event, 'reject')}>
          Keep separate{#if !narrow}<KbdBadge keys={formatShortcutKeys('h')} />{/if}
        </Button>
        <span class="merge" bind:this={mergeSlot}>
          <Button tone="info" surface={tier === 'check_carefully' ? 'outline' : 'solid'}
            ariaLabel={mergeLabel}
            disabled={!controller.canMerge} onclick={event => decide(event, 'accept')}>
            <span class="label">{mergeLabel}</span>{#if !narrow}<KbdBadge keys={formatShortcutKeys('l')} />{/if}
          </Button>
        </span>
      </div>
    </footer>
  {/if}
</article>

<style>
  .compare { display: flex; flex-direction: column; min-width: 0; height: 100%; min-height: 0; }
  .scroll { flex: 1; min-height: 0; overflow: auto; }
  .content { display: flex; flex-direction: column; gap: var(--section-gap); max-width: 880px; padding: var(--pane-pad-y) var(--page-gutter) var(--section-gap); }
  header, .table, .outcome, .evidence { display: flex; flex-direction: column; gap: var(--control-gap); }
  h2, h3, p, ul { margin: 0; }
  h2 { position: sticky; top: 0; z-index: 1; margin-bottom: calc(var(--control-gap) - var(--section-gap)); padding-block: var(--space-2); background: var(--bg-canvas); }
  h2:focus-visible { outline-offset: var(--space-1); }
  h3 { color: var(--text-muted); font-size: var(--font-size-xs); font-weight: var(--font-weight-medium, 500); }
  .columns { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); column-gap: var(--section-gap); }
  .who { display: flex; align-items: center; gap: var(--control-gap); min-width: 0; }
  .name { min-width: 0; padding: 0; border: 0; background: none; color: var(--text-primary); font: inherit; font-size: var(--font-size-lg); text-align: left; overflow-wrap: anywhere; }
  button.name { cursor: pointer; color: var(--accent-blue); }
  button.name:hover { text-decoration: underline; }
  .notes { color: var(--text-muted); font-size: var(--font-size-xs); }
  .notes:not(:has(p)) { display: none; }
  .verdict { display: flex; flex-wrap: wrap; align-items: center; gap: var(--control-gap); color: var(--text-primary); font-size: var(--font-size-sm); overflow-wrap: anywhere; }
  .warning { color: var(--status-warning-ink); font-size: var(--font-size-sm); }
  .muted { color: var(--text-muted); font-size: var(--font-size-sm); }
  .row { display: flex; flex-direction: column; gap: var(--space-1); padding-bottom: var(--control-gap); border-bottom: 1px solid var(--border-muted); }
  .cell { display: flex; min-width: 0; flex-direction: column; color: var(--text-primary); font-size: var(--font-size-sm); overflow-wrap: anywhere; }
  .none { color: var(--text-muted); }
  .outcome h3 { color: var(--text-secondary); font-size: var(--font-size-sm); font-weight: var(--font-weight-semibold); }
  .outcome ul { display: flex; flex-direction: column; gap: var(--space-1); padding-left: var(--space-6); color: var(--text-secondary); font-size: var(--font-size-sm); }
  label { display: flex; flex-direction: column; gap: var(--space-2); color: var(--text-secondary); font-size: var(--font-size-sm); }
  footer { flex: none; display: flex; flex-direction: column; gap: var(--space-2); padding: var(--pane-pad-y) var(--page-gutter); border-top: 1px solid var(--border-default); background: var(--bg-surface); }
  .armed { color: var(--status-warning-ink); font-size: var(--font-size-sm); text-align: right; }
  .armed:empty { position: absolute; }
  .actions { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: var(--control-gap); }
  .merge { display: flex; min-width: 0; }
  /* Lets a long name clip instead of pushing the button out of the pane. */
  .merge :global(.kit-button) { min-width: 0; }
  .label { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
</style>
