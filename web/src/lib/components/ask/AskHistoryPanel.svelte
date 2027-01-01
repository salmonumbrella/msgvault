<script lang="ts">
  import { Button, ConfirmDialog, EmptyState, foldText, IconButton, isComposingKey, SearchInput } from '@kenn-io/kit-ui';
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
    if (event.key !== 'Escape' || confirming || !filter || event.target === input || isComposingKey(event)) return;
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

<SidePanel title="History" {onclose}>
  <div class="touch-controls">
    {#if history.failed}
      <InlineNotice message="Could not load history" actionLabel="Try again" onaction={() => void history.load()} />
    {:else if !history.entries}
      <p role="status">Loading…</p>
    {:else if !history.entries.length}
      <EmptyState role="status" title="No questions yet" />
    {:else}
      {@const now = new Date()}
      <SearchInput block bind:inputEl={input} bind:value={filter} ariaLabel="Filter questions" placeholder="Filter questions" />
      {#each groupHistory(visible, now) as [label, rows] (label)}
        <h3>{label}</h3>
        <ul>
          {#each rows as entry (entry.id)}
            <li data-ask-history={entry.id}>
              <Button onclick={() => onchoose(entry.question)}>
                <span>{entry.question}</span>
                {#if entry.run_count > 1}<span>×{entry.run_count}</span>{/if}
                <span>{historyLine(entry, now)}</span>
              </Button>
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
      {:else}
        <EmptyState role="status" title="No matching questions" />
      {/each}
    {/if}
  </div>
  {#snippet footer()}
    {#if history.entries?.length && !history.failed}
      <div class="touch-controls">
        <Button label="Clear" onclick={() => { clearError = undefined; confirming = true; }} />
      </div>
    {/if}
  {/snippet}
</SidePanel>

<ConfirmDialog open={confirming} title="Clear search history?"
  message="This deletes every question, pinned ones too. You can't undo it."
  confirmLabel="Clear history" busyLabel="Clearing…" busy={clearing} error={clearError}
  oncancel={() => confirming = false} onconfirm={() => void clear()} />
