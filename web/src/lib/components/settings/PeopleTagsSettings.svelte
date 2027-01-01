<script lang="ts">
  import { Button, ConfirmDialog, foldText, IconButton, InlineRename, SearchInput, showFlash } from '@kenn-io/kit-ui';
  import Pencil from '@lucide/svelte/icons/pencil';
  import Trash2 from '@lucide/svelte/icons/trash-2';
  import { onDestroy, onMount, tick } from 'svelte';

  import type { APIClient } from '../../api/client';
  import { deletePersonCategory, listPersonCategories, renamePersonCategory } from '../../api/generated/api/api';
  import type { PersonCategorySummary } from '../../api/generated/models';
  import { tagKey, trimAttributeText } from '../../directory/attribute-text';
  import InlineNotice from '../common/InlineNotice.svelte';

  let { client, onOpenTag, onTagChange }: { client: APIClient; onOpenTag?: (tag: string) => void; onTagChange?: (from: string, to: string) => void } = $props();

  let tags = $state<PersonCategorySummary[]>([]);
  let loading = $state(true);
  let failed = $state(false);
  let query = $state('');
  let renaming = $state<string>();
  let merging = $state<{ from: PersonCategorySummary; into: string; answer: (merge: boolean) => void }>();
  let deleting = $state<PersonCategorySummary>();
  let deletePending = $state(false);
  let deleteError = $state('');
  let root = $state<HTMLElement>();
  let searchInput = $state<HTMLInputElement>();
  let focusTag = '';
  const listAbort = new AbortController();
  // The row being renamed stays, so filtering never drops what was typed.
  const visible = $derived(tags.filter(tag => tag.value === renaming || foldText(tag.value).includes(foldText(query.trim()))));
  const people = (count: number) => `${count.toLocaleString()} ${count === 1 ? 'person' : 'people'}`;

  async function load(): Promise<void> {
    loading = true;
    failed = false;
    try {
      const response = await listPersonCategories({ ...client, signal: listAbort.signal });
      if (response.data) tags = response.data.categories;
      else failed = true;
    } catch { failed = true; }
    finally {
      loading = false;
      // Rows from before a failed reload are out of date.
      if (failed) tags = [];
    }
  }
  onMount(() => void load());
  onDestroy(() => listAbort.abort());

  async function changed(message: string, from: string, to: string): Promise<void> {
    showFlash(message);
    onTagChange?.(from, to);
    await load();
  }

  function startRename(tag: string): void {
    focusTag = tag;
    renaming = tag;
  }

  const rowButton = (label: string) => Array.from(root?.querySelectorAll('button') ?? []).find(button => button.getAttribute('aria-label') === label);
  const renameButton = () => rowButton(`Rename ${focusTag}`) ?? searchInput;

  async function rename(tag: PersonCategorySummary, name: string): Promise<string | false | void> {
    // Tags and their counts may have changed elsewhere since the page loaded.
    const list = (await listPersonCategories(client)).data?.categories;
    if (!list) return "Couldn't load tags.";
    const key = tagKey(tag.value);
    const existing = list.find(other => tagKey(other.value) !== key && tagKey(other.value) === tagKey(name));
    const from = list.find(other => tagKey(other.value) === key) ?? tag;
    if (existing && !await new Promise<boolean>(answer => merging = { from, into: existing.value, answer })) return false;
    const to = existing?.value ?? trimAttributeText(name);
    const response = await renamePersonCategory({ from: tag.value, to }, client);
    if (!response.data) return response.error?.message ?? 'Could not rename tag.';
    focusTag = to;
    await changed(existing ? `Merged ${tag.value} into ${to} (${people(response.data.affected_people)} updated)` : `Renamed ${tag.value} to ${to}`, tag.value, to);
    if (renaming === tag.value) renaming = undefined;
  }

  function answerMerge(merge: boolean): void {
    merging?.answer(merge);
    merging = undefined;
  }

  async function askDelete(tag: string): Promise<void> {
    // More people may have the tag by now.
    await load();
    const fresh = tags.find(other => tagKey(other.value) === tagKey(tag));
    if (!fresh) return;
    // Loading disabled the button, which drops its focus. A cancelled question gives focus back to it.
    await tick();
    rowButton(`Delete ${fresh.value}`)?.focus();
    deleteError = '';
    deleting = fresh;
  }

  async function remove(): Promise<void> {
    const tag = deleting;
    if (!tag) return;
    deletePending = true;
    deleteError = '';
    try {
      const response = await deletePersonCategory({ value: tag.value }, client);
      if (!response.data) throw new Error(response.error?.message ?? 'Could not delete tag.');
      // This row is going, so the closing dialog must not hand focus back to it.
      searchInput?.focus();
      deleting = undefined;
      await changed(`Deleted ${tag.value}`, tag.value, '');
    } catch (cause) { deleteError = cause instanceof Error ? cause.message : 'Could not delete tag.'; }
    finally { deletePending = false; }
  }
</script>

<section class="block" aria-label="Tags" bind:this={root}>
  <h3>Tags</h3>
  <SearchInput value={query} bind:inputEl={searchInput} ariaLabel="Filter tags" placeholder="Filter tags" block oninput={value => query = value} />
  {#if failed}<InlineNotice message="Couldn't load tags." actionLabel="Retry" onaction={() => void load()} />{/if}
  {#if visible.length}
    <ul class="list">
      {#each visible as tag (tag.value)}
        <li>
          {#if renaming === tag.value}
            <InlineRename class="rename" name={tag.value} ariaLabel={`New name for ${tag.value}`} onsave={name => rename(tag, name)} onclose={() => (renaming = undefined)} returnFocus={renameButton}>
              {#snippet actions({ saving, save, cancel })}
                <Button size="sm" surface="soft" label="Cancel" disabled={saving} onclick={cancel} />
                <Button size="sm" surface="soft" label="Save" disabled={saving} onclick={save} />
              {/snippet}
            </InlineRename>
          {:else}
            <span class="name">{tag.value}</span>
            <span class="muted">{people(tag.person_count)}</span>
            <span class="actions">
              <Button size="sm" surface="soft" label="Show in People" ariaLabel={`Show ${tag.value} in People`} onclick={() => onOpenTag?.(tag.value)} />
              <IconButton size="sm" ariaLabel={`Rename ${tag.value}`} disabled={loading || renaming !== undefined} onclick={() => startRename(tag.value)}><Pencil size={14} aria-hidden="true" /></IconButton>
              <IconButton size="sm" tone="danger" ariaLabel={`Delete ${tag.value}`} disabled={loading || renaming !== undefined} onclick={() => void askDelete(tag.value)}><Trash2 size={14} aria-hidden="true" /></IconButton>
            </span>
          {/if}
        </li>
      {/each}
    </ul>
  {:else if loading}<p class="muted" role="status">Loading tags…</p>
  {:else if !failed}<p class="muted">{tags.length ? 'No tags match' : 'No tags yet'}</p>{/if}

{#if merging}
  <ConfirmDialog
    open
    tone="info"
    title="Merge tags"
    message={`Merge ${merging.from.value} into ${merging.into}? This changes ${people(merging.from.person_count)}.`}
    confirmLabel="Merge tags"
    onconfirm={() => answerMerge(true)}
    oncancel={() => answerMerge(false)}
  />
{/if}
{#if deleting}
  <ConfirmDialog
    open
    title="Delete tag"
    message={`Remove ${deleting.value} from ${people(deleting.person_count)}? Their earlier values stay in history.`}
    error={deleteError || undefined}
    confirmLabel="Delete tag"
    busy={deletePending}
    onconfirm={() => void remove()}
    oncancel={() => (deleting = undefined)}
  />
{/if}
</section>

<style>
  .block {
    display: grid;
    gap: var(--field-gap);
    min-width: 0;
  }
  h3 {
    margin: 0;
    font-size: var(--font-size-md);
    font-weight: var(--font-weight-semibold);
  }
  .list {
    display: grid;
    margin: 0;
    padding: 0;
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-md);
    list-style: none;
  }
  .list li {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--control-gap);
    min-width: 0;
    min-height: var(--control-h-lg);
    padding: var(--space-1) var(--pane-pad-x);
  }
  .list li + li {
    border-top: 1px solid var(--border-muted);
  }
  .name {
    flex: 1;
    min-width: min(12rem, 100%);
    overflow-wrap: anywhere;
    color: var(--text-primary);
    font-size: var(--font-size-sm);
  }
  /* Tags can differ only in repeated spaces. */
  .name,
  .block :global(.kit-confirm-dialog__message) {
    white-space: pre-wrap;
  }
  .actions {
    display: flex;
    align-items: center;
    gap: var(--control-gap);
  }
  li > :global(.rename) {
    flex: 1;
    min-width: 0;
  }
  /* Lets the field shrink, so Cancel and Save stay inside a narrow row. */
  li :global(.rename .kit-text-input) {
    min-width: 0;
  }
  .muted {
    margin: 0;
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }
  /* A wrapped row's buttons sit nearer their own name than the next one. */
  @media (max-width: 640px) {
    .list li { padding-block: var(--pane-pad-x); }
  }
</style>
