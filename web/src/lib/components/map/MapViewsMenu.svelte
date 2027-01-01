<script lang="ts">
  import {
    appShortcuts, Button, IconButton, Menu, MenuContent, MenuItem, MenuTrigger, Popover, showFlash,
  } from '@kenn-io/kit-ui';
  import Check from '@lucide/svelte/icons/check';
  import Ellipsis from '@lucide/svelte/icons/ellipsis';
  import GripVertical from '@lucide/svelte/icons/grip-vertical';
  import { tick } from 'svelte';

  import type { MapView } from '../../api/generated/models';
  import type { MapViews, ViewLocation } from '../../map/views.svelte';
  import MapViewDialog from './MapViewDialog.svelte';

  interface Props {
    views: MapViews;
    /** The view the address names. */
    current: number | null;
    /** How many people a link limits the map to, which no view keeps. */
    chosenPeople: number;
    /** What is on screen now: the area and the filter words. */
    readLocation: () => ViewLocation | null;
    onChoose: (view: MapView) => void;
    /** A view was saved from, or updated to, what is on screen. */
    onSaved: (view: MapView) => void;
    onDelete: (view: MapView) => void;
  }

  let { views, current, chosenPeople, readLocation, onChoose, onSaved, onDelete }: Props = $props();

  let open = $state(false);
  let body = $state<HTMLElement>();
  let dialog = $state.raw<{ rename: MapView } | { save: ViewLocation } | null>(null);
  let announcement = $state('');
  let dragged = $state.raw<MapView | null>(null);
  /** The gap the dragged view would drop into: 0 is above the first row. */
  let dropAt = $state<number | null>(null);
  let moving = false;

  const list = $derived(views.list);
  const active = $derived(list?.find((view) => view.id === current));
  // The view chosen or saved last, unless the list shows it has since been deleted.
  const updatable = $derived(list && !list.some((view) => view.id === views.last?.id) ? null : views.last);
  const note = $derived(chosenPeople === 0 ? ''
    : chosenPeople === 1 ? 'The chosen person is not saved with the view.'
    : `The ${chosenPeople} chosen people are not saved with the view.`);

  // The panel's own scope keeps the map's F and I out of it.
  $effect(() => {
    if (open) return appShortcuts.pushScope('map-views');
  });

  function notify(message: string): void {
    showFlash(message, { tone: 'danger', durationMs: 8000 });
  }

  function opened(next: boolean): void {
    if (!next) return;
    announcement = '';
    void views.load();
  }

  function retry(): void {
    // The button goes while the list loads, so the panel takes its focus.
    body?.closest<HTMLElement>('[role="dialog"]')?.focus({ preventScroll: true });
    void views.load();
  }

  /** The panel closes first, so closing the dialog returns focus to the button. */
  async function openDialog(close: () => void, next: NonNullable<typeof dialog>): Promise<void> {
    close();
    await tick();
    dialog = next;
  }

  function saveCurrent(close: () => void): void {
    const location = readLocation();
    if (location) void openDialog(close, { save: location });
  }

  async function update(close: () => void): Promise<void> {
    const location = readLocation();
    const target = views.last;
    if (!location || !target) return;
    close();
    const refusal = await views.update(target, location);
    if (refusal) notify(refusal);
    else onSaved(views.last!);
  }

  async function save(name: string): Promise<string | null> {
    if (!dialog) return null;
    if ('rename' in dialog) return views.rename(dialog.rename, name);
    const refusal = await views.save(name, dialog.save);
    if (!refusal) onSaved(views.last!);
    return refusal;
  }

  async function move(view: MapView, to: number): Promise<void> {
    // A second move before the first is saved would look like another browser's change.
    if (moving || !list || to < 0 || to >= list.length) return;
    moving = true;
    const focused = document.activeElement as HTMLElement | null;
    const refusal = await views.move(view, to);
    moving = false;
    if (refusal) notify(refusal);
    else announcement = `${view.name}, ${to + 1} of ${views.list?.length}`;
    await tick();
    // Moving a row in the page drops its focus.
    if (focused?.isConnected && document.activeElement === document.body) focused.focus({ preventScroll: true });
  }

  function moveByKey(event: KeyboardEvent, view: MapView, index: number): void {
    if (!event.altKey || (event.key !== 'ArrowUp' && event.key !== 'ArrowDown')) return;
    event.preventDefault();
    event.stopPropagation();
    void move(view, index + (event.key === 'ArrowUp' ? -1 : 1));
  }

  function startDrag(event: DragEvent, view: MapView): void {
    if (!event.dataTransfer) return;
    dragged = view;
    // Firefox starts no drag without data.
    event.dataTransfer.setData('text/plain', view.name);
    event.dataTransfer.effectAllowed = 'move';
    const row = (event.currentTarget as HTMLElement).parentElement!;
    event.dataTransfer.setDragImage(row, 12, row.clientHeight / 2);
  }

  function dragOver(event: DragEvent, index: number): void {
    if (!dragged) return;
    event.preventDefault();
    const { top, height } = (event.currentTarget as HTMLElement).getBoundingClientRect();
    dropAt = index + (event.clientY < top + height / 2 ? 0 : 1);
  }

  function drop(event: DragEvent): void {
    const view = dragged;
    const gap = dropAt;
    endDrag();
    if (!view || gap === null || !list) return;
    event.preventDefault();
    const from = list.findIndex((item) => item.id === view.id);
    const to = gap > from ? gap - 1 : gap;
    if (from >= 0 && to !== from) void move(view, to);
  }

  function endDrag(): void {
    dragged = null;
    dropAt = null;
  }
</script>

<Popover bind:open ariaLabel="Saved views" align="end" padding="none" class="map-views-panel"
  width="var(--map-views-width)" maxWidth="var(--map-views-width)" onopenchange={opened}>
  {#snippet trigger({ toggle })}
    <Button class="map-views-button" tone={active ? 'info' : 'neutral'} surface={active ? 'soft' : 'outline'}
      label={active?.name ?? 'Views'} title={active?.name} onclick={toggle} />
  {/snippet}
  {#snippet children({ close })}
    <div class="views" bind:this={body}>
      {#if list === null}
        {#if views.failed}
          <p class="views__note" role="alert">Couldn't load your views.</p>
          <div class="views__retry"><Button size="sm" surface="soft" label="Retry" onclick={retry} /></div>
        {:else}
          <p class="views__note" role="status">Loading views…</p>
        {/if}
      {:else if !list.length}
        <p class="views__note">No saved views yet.</p>
      {:else}
        <ul class="views__list" ondragleave={(event) => {
          if (!event.currentTarget.contains(event.relatedTarget as Node | null)) dropAt = null;
        }}>
          {#each list as view, index (view.id)}
            <li class="view" data-map-view-id={view.id}
              class:view--drop-before={dropAt === index}
              class:view--drop-after={dropAt === list.length && index === list.length - 1}
              ondragover={(event) => dragOver(event, index)} ondrop={drop}>
              <!-- Firefox won't drag a button, so the grip is the part that drags. Alt+arrows move a view by keyboard. -->
              <span class="view__grip" draggable="true" aria-hidden="true"
                ondragstart={(event) => startDrag(event, view)} ondragend={endDrag}>
                <GripVertical size={14} aria-hidden="true" />
              </span>
              <span class="view__check">{#if view.id === current}<Check size={14} aria-hidden="true" />{/if}</span>
              <button type="button" class="view__open kit-control-states" title={view.name}
                aria-current={view.id === current ? 'true' : undefined}
                onclick={() => { close(); onChoose(view); }}
                onkeydown={(event) => moveByKey(event, view, index)}>
                <span>{view.name}</span>
              </button>
              <span class="view__menu">
                <Menu align="end">
                  <MenuTrigger ariaLabel={`${view.name} actions`} title="Actions">
                    {#snippet child({ attachment })}
                      <IconButton size="sm" ariaLabel={`${view.name} actions`} title="Actions" {@attach attachment}>
                        <Ellipsis size={14} aria-hidden="true" />
                      </IconButton>
                    {/snippet}
                  </MenuTrigger>
                  <MenuContent ariaLabel={`${view.name} actions`}>
                    <MenuItem onselect={() => void openDialog(close, { rename: view })}>Rename…</MenuItem>
                    <MenuItem disabled={index === 0} keyshortcuts="Alt+ArrowUp" onselect={() => void move(view, index - 1)}>
                      Move up
                      {#snippet trailing()}<span class="view__keys">Alt+↑</span>{/snippet}
                    </MenuItem>
                    <MenuItem disabled={index === list.length - 1} keyshortcuts="Alt+ArrowDown" onselect={() => void move(view, index + 1)}>
                      Move down
                      {#snippet trailing()}<span class="view__keys">Alt+↓</span>{/snippet}
                    </MenuItem>
                    <MenuItem tone="danger" onselect={() => onDelete(view)}>Delete</MenuItem>
                  </MenuContent>
                </Menu>
              </span>
            </li>
          {/each}
        </ul>
      {/if}
      <div class="views__actions">
        {#if updatable}
          <button type="button" class="views__action kit-control-states" disabled={list === null}
            title={`Update “${updatable.name}” to this map`} onclick={() => void update(close)}>
            <span>Update “{updatable.name}” to this map</span>
          </button>
        {/if}
        <button type="button" class="views__action kit-control-states" disabled={list === null} onclick={() => saveCurrent(close)}>
          <span>Save current view…</span>
        </button>
      </div>
      <div class="kit-sr-only" aria-live="polite">{announcement}</div>
    </div>
  {/snippet}
</Popover>

{#if dialog}
  {#if 'rename' in dialog}
    <MapViewDialog title="Rename view" submitLabel="Rename" initialName={dialog.rename.name} onSave={save} onclose={() => (dialog = null)} />
  {:else}
    <MapViewDialog title="Save current view" submitLabel="Save" {note} onSave={save} onclose={() => (dialog = null)} />
  {/if}
{/if}

<style>
  /* A long name is cut short. */
  :global(.kit-button.map-views-button) {
    min-width: 0;
    max-width: min(16rem, 100%);
  }

  /* On a phone the header is nearly full, so one width for any name keeps the buttons from
   * wrapping when a view is chosen, which would resize the map. */
  @media (max-width: 640px) {
    :global(.kit-button.map-views-button) {
      width: 7rem;
    }
  }

  :global(.map-views-panel) {
    --map-views-width: min(320px, calc(100vw - 2 * var(--page-gutter)));
  }

  @media (max-width: 640px) {
    :global(.map-views-panel) {
      --map-views-width: calc(100vw - 2 * var(--page-gutter));
    }
  }

  /* No taller than the panel, so the list scrolls and the two actions below it stay in sight.
   * The panel itself stays a block: its scroll fades would become items of a flex column. */
  .views {
    display: flex;
    box-sizing: border-box;
    max-height: calc(var(--kit-popover-max-height, 80vh) - 2 * var(--border-width, 1px));
    flex-direction: column;
    padding: var(--space-2);
  }

  .views__note {
    margin: 0;
    padding: var(--space-2) var(--space-3);
    color: var(--text-muted);
  }

  .views__retry {
    padding: 0 var(--space-3) var(--space-2);
  }

  .views__list {
    min-height: 0;
    margin: 0;
    padding: 0;
    overflow-y: auto;
    list-style: none;
  }

  .view {
    position: relative;
    display: flex;
    min-height: var(--control-h);
    align-items: center;
    border-radius: var(--radius-sm);
  }

  .view:hover {
    background: var(--bg-surface-hover);
  }

  /* Where the dragged view will land. */
  .view--drop-before::before,
  .view--drop-after::after {
    position: absolute;
    right: 0;
    left: 0;
    height: 2px;
    background: var(--accent-blue);
    content: '';
    pointer-events: none;
  }

  .view--drop-before::before {
    top: 0;
  }

  .view--drop-after::after {
    bottom: 0;
  }

  .view__grip,
  .view__check {
    display: flex;
    width: 20px;
    flex: none;
    align-self: stretch;
    align-items: center;
    justify-content: center;
  }

  .view__grip {
    color: var(--text-muted);
    cursor: grab;
  }

  .view__open,
  .views__action {
    display: flex;
    min-width: 0;
    min-height: var(--control-h);
    align-items: center;
    border: 0;
    border-radius: var(--radius-sm);
    background: none;
    color: var(--text-primary);
    font: inherit;
    text-align: left;
    cursor: pointer;
  }

  .view__open {
    flex: 1;
    align-self: stretch;
    padding: 0 var(--space-2);
  }

  .view__open span,
  .views__action span {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .view__menu {
    display: flex;
    flex: none;
  }

  .views__actions {
    display: flex;
    flex: none;
    flex-direction: column;
    margin-top: var(--space-2);
    padding-top: var(--space-2);
    border-top: 1px solid var(--border-default);
  }

  .views__action {
    padding: 0 var(--space-3);
  }

  .views__action:hover:not(:disabled) {
    background: var(--bg-surface-hover);
  }

  .views__action:disabled {
    color: var(--text-muted);
    cursor: default;
  }

  .view__open:focus-visible,
  .views__action:focus-visible {
    outline: var(--focus-ring);
    outline-offset: -2px;
  }

  .view__keys {
    color: var(--text-muted);
  }

  /* Touch has neither a drag nor an Alt key: rows grow, and the "…" menu moves views. */
  @media (hover: none), (pointer: coarse) {
    .view__grip,
    .view__keys {
      display: none;
    }

    .view,
    .view__open,
    .views__action {
      min-height: 44px;
    }

    :global(:root:root .view__menu .kit-icon-button--sm) {
      width: 44px;
      height: 44px;
    }
  }
</style>
