<script lang="ts">
  import { Button, Card, ConfirmDialog, EmptyState, foldText, IconButton, isComposingKey, SearchInput } from '@kenn-io/kit-ui';
  import Pin from '@lucide/svelte/icons/pin';
  import PinOff from '@lucide/svelte/icons/pin-off';
  import Trash2 from '@lucide/svelte/icons/trash-2';
  import { onMount, tick } from 'svelte';
  import type { AskHistoryEntry } from '../../api/generated/models';
  import { groupHistory, historyLine } from '../../ask';
  import type { AskHistory } from '../../ask-history.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import SidePanel from '../common/SidePanel.svelte';

  let { history, onchoose, onclose }: {
    history: AskHistory;
    onchoose: (question: string) => void;
    onclose: () => void;
  } = $props();

  let filter = $state('');
  let input = $state<HTMLInputElement>();
  let confirming = $state(false);
  let clearing = $state(false);
  let clearError = $state<string>();
  let pinning = $state<number>();
  const query = $derived(foldText(filter.trim()));
  const visible = $derived(history.entries?.filter(row => foldText(row.question).includes(query)) ?? []);

  onMount(() => { void history.load(); });

  function escape(event: KeyboardEvent) {
    if (event.key !== 'Escape' || confirming || !filter || !input?.isConnected || event.target === input || isComposingKey(event)) return;
    event.preventDefault();
    event.stopPropagation();
    filter = '';
    input?.focus();
  }

  async function pin(entry: AskHistoryEntry) {
    pinning = entry.id;
    await history.setPinned(entry);
    pinning = undefined;
    await tick();
    if (document.activeElement === document.body || document.activeElement === input?.closest('[role="dialog"]')) {
      document.querySelector<HTMLElement>(`[data-ask-history="${entry.id}"] .pin button`)?.focus();
    }
  }

  async function clear() {
    clearing = true;
    if (await history.clear()) {
      filter = '';
      confirming = false;
    } else clearError = 'Could not clear history';
    clearing = false;
  }
</script>

<svelte:window onkeydowncapture={escape} />

{#snippet clearAction()}
  <Button label="Clear" tone="danger" surface="soft" onclick={() => { clearError = undefined; confirming = true; }} />
{/snippet}

<!-- One wrapper gives every button here its 44 on touch: the panel's close and footer, and the dialog. -->
<div class="touch-controls">
  <SidePanel title="History" {onclose} footer={history.entries?.length && !history.failed ? clearAction : undefined}>
    <div class="panel">
      {#if history.failed}
        <InlineNotice message="Could not load history" actionLabel="Try again" onaction={() => void history.load()} />
      {:else if !history.entries}
        <p class="muted" role="status">Loading…</p>
      {:else if !history.entries.length}
        <EmptyState role="status" title="No questions yet" />
      {:else}
        <SearchInput block bind:inputEl={input} bind:value={filter} ariaLabel="Filter questions" placeholder="Filter questions" />
        {#each groupHistory(visible, new Date()) as [label, rows] (label)}
          <section>
            <h3>{label}</h3>
            <ul>
              {#each rows as entry (entry.id)}
                <li data-ask-history={entry.id}>
                  <Card padding="sm" onclick={() => onchoose(entry.question)}>
                    <span class="text">
                      <span class="line">
                        <span class="question">{entry.question}</span>
                        {#if entry.run_count > 1}<span class="muted">×{entry.run_count}</span>{/if}
                      </span>
                      <span class="muted">{historyLine(entry, new Date())}</span>
                    </span>
                  </Card>
                  <span class="pin">
                    <IconButton ariaLabel={`${entry.pinned ? 'Unpin' : 'Pin'} ${entry.question}`}
                      disabled={pinning !== undefined} onclick={() => void pin(entry)}>
                      {#if entry.pinned}<PinOff size={16} />{:else}<Pin size={16} />{/if}
                    </IconButton>
                  </span>
                  <IconButton ariaLabel={`Delete ${entry.question}`} onclick={() => history.remove(entry)}>
                    <Trash2 size={16} />
                  </IconButton>
                </li>
              {/each}
            </ul>
          </section>
        {:else}
          <EmptyState role="status" title="No matching questions" />
        {/each}
      {/if}
    </div>
  </SidePanel>

  <ConfirmDialog open={confirming} title="Clear search history?"
    message="This deletes every question, pinned ones too. You can't undo it."
    confirmLabel="Clear history" busyLabel="Clearing…" busy={clearing} error={clearError}
    oncancel={() => confirming = false} onconfirm={() => void clear()} />
</div>

<style>
  /* The other side panels' frame; a group's heading sits a field gap above its rows. */
  .panel { display: grid; grid-template-columns: minmax(0, 1fr); gap: var(--section-gap); padding: var(--pane-pad-y) var(--pane-pad-x); overflow-wrap: anywhere; }
  section { display: grid; grid-template-columns: minmax(0, 1fr); gap: var(--field-gap); }
  h3 { margin: 0; color: var(--text-primary); font-size: var(--font-size-md); font-weight: var(--font-weight-semibold); }
  ul { display: grid; grid-template-columns: minmax(0, 1fr); gap: var(--control-gap); margin: 0; padding: 0; list-style: none; }
  li { display: grid; grid-template-columns: minmax(0, 1fr) auto auto; align-items: center; column-gap: var(--space-tight); }
  /* The row is a card, as an answer on the page is, with the same two text sizes. */
  .text { display: flex; flex-direction: column; font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .line { display: flex; align-items: baseline; gap: var(--space-group); }
  .question { min-width: 0; flex: 1; font-size: var(--type-body-size); line-height: var(--type-body-line); font-weight: var(--font-weight-medium, 500); }
  .muted { color: var(--text-muted); }
  p { margin: 0; font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .pin { display: flex; }

  /* A touch screen's buttons are 44 high (app.css), so the filter box is too. */
  @media (hover: none), (pointer: coarse) {
    .panel { --kit-control-height: 44px; }
  }

  /* On a phone the typed words are 16, so iOS doesn't zoom on focus. */
  @media (max-width: 640px) {
    .panel :global(.kit-text-input) { font-size: var(--field-text-size); }
  }
</style>
