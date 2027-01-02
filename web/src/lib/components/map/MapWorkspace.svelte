<script lang="ts">
  import {
    appShortcuts, Button, Chip, EmptyState, IconButton, jsonCodec, LoadError, matchesWords, MEDIA, Menu, MenuContent,
    MenuItem, MenuTrigger, PageHeader, Setting, showFlash, VirtualList,
  } from '@kenn-io/kit-ui';
  import Check from '@lucide/svelte/icons/check';
  import ChevronDown from '@lucide/svelte/icons/chevron-down';
  import X from '@lucide/svelte/icons/x';
  import type { FeatureCollection } from 'geojson';
  import { onDestroy, onMount, tick, untrack } from 'svelte';
  import { MediaQuery, SvelteSet } from 'svelte/reactivity';
  import { listMapPeople } from '../../api/generated/api/api';
  import type { APIClient } from '../../api/client';
  import type { PlacedPerson } from '../../api/generated/models';
  import { loadFailureFrom, type LoadFailure } from '../../explore/loader.svelte';
  import { inView, listOrder, placeName, urgentFact, type Bounds, type Camera } from '../../map/view';
  import worldURL from '../../map/world.json?url';
  import { reportError } from '../../telemetry/actions';
  import { RowGeometry } from '../../theme/preferences.svelte';
  import IdentityAvatar from '../common/IdentityAvatar.svelte';
  import AddToGroupDialog from './AddToGroupDialog.svelte';
  import type MapCanvas from './MapCanvas.svelte';

  interface Props {
    client: APIClient;
    /** The words in the filter box. */
    query: string;
    /** People a link limits the map to; empty shows everyone. */
    chosen: number[];
    /** The IDs of the selected people, changed in place, so a caller that holds them keeps them past this page. */
    picked?: SvelteSet<number>;
    onOpenPerson: (id: number) => void;
    onShowEveryone: () => void;
  }

  let { client, query, chosen, picked = new SvelteSet(), onOpenPerson, onShowEveryone }: Props = $props();

  const savedView = new Setting<Camera | null>('msgvault.map.view', null, jsonCodec(
    (value): value is Camera | null => Array.isArray(value) && value.length === 3 && value.every(Number.isFinite),
  ));
  const rowHeight = new RowGeometry('--person-list-item-h');
  /** Zoom to selection goes no closer than about one town. */
  const SELECTION_ZOOM = 12;
  /** The most people the server takes at once: store.MaxPersonBatch. */
  const MAX_ADDED = 500;
  const LIMIT = `Select up to ${MAX_ADDED} people to add them to a group.`;
  // Drawing takes a mouse, so a touch screen is offered All in view alone.
  const touch = new MediaQuery(MEDIA.touch);

  let loaded = $state.raw<{ people: PlacedPerson[]; world: FeatureCollection; Canvas: typeof MapCanvas }>();
  let failure = $state.raw<LoadFailure | null>(null);
  let canvas = $state<MapCanvas>();
  let drawable = $state(true);
  let bounds = $state.raw<Bounds | null>(null);
  let listOpen = $state(false);
  let listFocused = $state(false);
  let pointedID = $state<number | null>(null);
  let activeID = $state<number | null>(null);
  let list = $state<HTMLElement>();
  let headerActions = $state<HTMLElement>();
  let lasso = $state(false);
  let selectOpen = $state(false);
  let selectionBar = $state<HTMLElement>();
  /** Who the Add to group dialog is for: the selection, or the person whose card asked. */
  let adding = $state.raw<'selection' | PlacedPerson | null>(null);
  let request: AbortController | undefined;

  const everyone = $derived(loaded?.people ?? []);
  const limited = $derived.by(() => {
    if (!chosen.length) return everyone;
    const ids = new Set(chosen);
    return everyone.filter((person) => ids.has(person.id));
  });
  const shown = $derived.by(() => {
    const matches = matchesWords(query);
    return limited.filter((person) => matches([person.display_name, ...person.organizations, placeName(person), person.address]));
  });
  const inside = $derived(bounds ? shown.filter((person) => inView(person, bounds!)) : []);
  const selected = $derived(picked.size ? everyone.filter((person) => picked.has(person.id)) : []);
  const hidden = $derived(selected.length - shown.filter((person) => picked.has(person.id)).length);
  const summary = $derived(
    `${selected.length.toLocaleString()} selected${hidden ? ` (${hidden.toLocaleString()} hidden by filter)` : ''}`,
  );
  const selecting = $derived(drawable && selected.length > 0);
  const tooMany = $derived(selected.length > MAX_ADDED);
  // Without a map there is no view, so the list holds everyone shown.
  const rows = $derived([...(selecting ? selected : drawable ? inside : shown)].sort(listOrder));
  const mapped = $derived(drawable && everyone.length > 0);
  const listShown = $derived(!drawable || listOpen);
  const ringID = $derived(pointedID ?? (listFocused ? activeID : null));
  const nobodyInView = $derived(mapped && bounds !== null && shown.length > 0 && inside.length === 0);
  const status = $derived.by(() => {
    if (failure) return '';
    if (!loaded) return 'Loading people…';
    if (!everyone.length) return '';
    if (!limited.length) return 'None of the chosen people are on the map';
    if (!shown.length) return `No one matches “${query.trim()}”`;
    if (!drawable) return "This browser can't draw the map, which needs WebGL";
    if (!bounds) return 'Loading people…';
    if (!inside.length) return 'No one in view';
    return `${inside.length.toLocaleString()} in view, of ${shown.length.toLocaleString()} on the map`;
  });

  async function fetchWorld(signal: AbortSignal): Promise<FeatureCollection> {
    const response = await fetch(worldURL, { signal });
    if (!response.ok) throw new Error(`The world outline answered ${response.status}.`);
    return await response.json() as FeatureCollection;
  }

  /** The people, the outline and the map code, which only this page loads. */
  async function load(): Promise<void> {
    request?.abort();
    const current = request = new AbortController();
    failure = null;
    try {
      const [result, module, world] = await Promise.all([
        listMapPeople({ ...client, signal: current.signal }),
        import('./MapCanvas.svelte'),
        fetchWorld(current.signal),
      ]);
      if (current.signal.aborted) return;
      if (!result.data) {
        failure = { code: result.response.status, message: result.error?.message, unreachable: false };
        return;
      }
      const people = result.data.people.map((person) => ({
        ...person,
        display_name: person.display_name || `Person ${person.id}`,
      }));
      loaded = { people, world, Canvas: module.default };
    } catch (cause) {
      if (!current.signal.aborted) failure = loadFailureFrom(cause);
    }
  }

  function fail(): void {
    loaded = undefined;
    failure = { message: 'The map could not be drawn.', unreachable: false };
  }

  function moved(next: Bounds, camera: Camera): void {
    bounds = next;
    savedView.set(camera);
  }

  function choose(person: PlacedPerson): void {
    activeID = person.id;
    if (drawable) canvas?.show(person.id);
    else onOpenPerson(person.id);
  }

  export function fitAll(): void {
    canvas?.fit();
  }

  /** Adds people to the selection. */
  function select(ids: number[]): void {
    for (const id of ids) picked.add(id);
  }

  function clearSelection(): void {
    const held = selectionBar?.contains(document.activeElement);
    picked.clear();
    if (held) keepFocus();
  }

  /** Whether there is a map to draw a lasso on, and a mouse to draw it with. */
  export function canLasso(): boolean {
    return mapped && !touch.current;
  }

  /** Turns Lasso select on or off from the keyboard. */
  export function toggleLasso(): void {
    if (canLasso()) lasso = !lasso;
  }

  /** Takes an Esc that no card, menu or dialog used: it leaves the lasso, then clears the selection. */
  export function escape(): void {
    if (lasso) lasso = false;
    else if (selected.length) clearSelection();
  }

  $effect(() => {
    if (selectOpen) return appShortcuts.pushScope('map-select-menu');
  });

  /** Shows or hides People in view from the keyboard, taking focus with it. */
  export async function toggleList(): Promise<void> {
    if (!mapped) return;
    if (listOpen) {
      closeList(list?.contains(document.activeElement) ?? false);
      return;
    }
    listOpen = true;
    await tick();
    list?.querySelector<HTMLElement>('.kit-virtual-list')?.focus();
  }

  /** Takes focus from a control that is about to go, so it doesn't fall to the page body. */
  function keepFocus(): void {
    // Without a map the header has no buttons, and the list is there instead.
    (headerActions?.querySelector('button') ?? list?.querySelector<HTMLElement>('.kit-virtual-list'))?.focus();
  }

  function closeList(returnFocus: boolean): void {
    listOpen = false;
    listFocused = false;
    pointedID = null;
    if (returnFocus) headerActions?.querySelector<HTMLElement>('button[aria-expanded]')?.focus();
  }

  // A link that chooses other people while the page is open frames them.
  const chosenKey = $derived(chosen.join(','));
  let framedKey = untrack(() => chosen.join(','));
  $effect(() => {
    const key = chosenKey;
    if (!canvas || key === framedKey) return;
    framedKey = key;
    if (key) untrack(() => canvas!.fit(limited));
  });

  $effect(() => {
    if (failure) return reportError(() => client, () => 'other');
  });

  onMount(() => { void load(); });
  onDestroy(() => {
    request?.abort();
    rowHeight.destroy();
  });
</script>

{#snippet personRow(person: PlacedPerson)}
  <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions (the list opens its active row with Enter) -->
  <div class="row" onclick={() => choose(person)} onpointerenter={() => (pointedID = person.id)} onpointerleave={() => (pointedID = null)}>
    <IdentityAvatar label={person.display_name} seed={`person:${person.id}`} size={32} />
    <div class="row__text">
      <span class="row__name">{person.display_name}</span>
      {#if person.days_overdue != null}
        <span class="row__detail"><span class="row__overdue">{urgentFact(person)}</span>{person.organizations.length ? ` · ${person.organizations.join(', ')}` : ''}</span>
      {:else if person.organizations.length}
        <span class="row__detail">{person.organizations.join(', ')}</span>
      {/if}
    </div>
  </div>
{/snippet}

<main class="map-page" aria-label="Map">
  <div class="map-page__header">
    <PageHeader title="Map">
      {#snippet actions()}
        {#if mapped}
          <div class="map-page__actions" bind:this={headerActions}>
            <Button surface="outline" label="Fit all" onclick={fitAll} />
            <Button tone={listOpen ? 'info' : 'neutral'} surface={listOpen ? 'soft' : 'outline'} label={selecting ? 'Selected people' : 'People in view'} ariaExpanded={listOpen} onclick={() => (listOpen ? closeList(false) : (listOpen = true))} />
            <!-- After the list button: closing the list focuses the first button with aria-expanded. -->
            <Menu align="end" bind:open={selectOpen}>
              <MenuTrigger class={['map-page__select', lasso && 'map-page__select--on']}>Select <ChevronDown size={14} aria-hidden="true" /></MenuTrigger>
              <MenuContent ariaLabel="Select">
                <MenuItem disabled={!inside.length} onselect={() => select(inside.map((person) => person.id))}>All in view</MenuItem>
                {#if !touch.current}
                  <MenuItem onselect={() => showFlash('Hold Shift and drag on the map to draw a box.')}>
                    Box select
                    {#snippet trailing()}⇧ drag{/snippet}
                  </MenuItem>
                  <MenuItem checked={lasso} keyshortcuts="L" onselect={() => (lasso = !lasso)}>
                    {#snippet icon()}{#if lasso}<Check size={14} />{/if}{/snippet}
                    Lasso select
                    {#snippet trailing()}L{/snippet}
                  </MenuItem>
                {/if}
              </MenuContent>
            </Menu>
          </div>
        {/if}
      {/snippet}
    </PageHeader>
    <div class="map-page__status">
      <p role="status">{status}</p>
      {#if nobodyInView}<Button size="sm" surface="soft" label="Fit all" onclick={() => { keepFocus(); fitAll(); }} />{/if}
      {#if chosen.length}
        {@const label = `${chosen.length} chosen ${chosen.length === 1 ? 'person' : 'people'}`}
        <Chip size="sm" tone="neutral" uppercase={false}>
          {label}
          {#snippet trailing()}
            <IconButton size="sm" ariaLabel={`Stop showing only ${label}`} onclick={() => { keepFocus(); onShowEveryone(); }}><X size={12} aria-hidden="true" /></IconButton>
          {/snippet}
        </Chip>
      {/if}
      {#if mapped}
        <!-- Outlives the bar, so the first count is announced. -->
        <span class="kit-sr-only" role="status" aria-label="Selection status">{summary}{tooMany ? `. ${LIMIT}` : ''}</span>
      {/if}
    </div>
  </div>

  <div class="map-page__body" class:map-page__body--split={drawable && listShown}>
    {#if failure}
      <LoadError title="Can't load the map" code={failure.code} unreachable={failure.unreachable} message={failure.message} onretry={() => void load()} />
    {:else if loaded && !everyone.length}
      <EmptyState role="status" title="No one is on the map yet"
        description="To put someone on the map, save them in People, then add an address with a town and a region or country under Details." />
    {:else if loaded}
      {#if drawable}
        {@const Canvas = loaded.Canvas}
        {#if selected.length}
          <div class="map-page__selection kit-popover-card" bind:this={selectionBar}>
            <span class="map-page__count">{summary}</span>
            {#if tooMany}<span>{LIMIT}</span>{/if}
            <!-- Wraps apart from the count, so the buttons stay together as far as they fit. -->
            <div class="map-page__selection-actions">
              <Button size="sm" surface="soft" label="Zoom to selection" onclick={() => canvas?.fit(selected, true, SELECTION_ZOOM)} />
              {#if !tooMany}<Button size="sm" surface="soft" label="Add to group" onclick={() => (adding = 'selection')} />{/if}
              <Button size="sm" surface="soft" label="Clear selection" onclick={clearSelection} />
            </div>
          </div>
        {/if}
        <Canvas bind:this={canvas} world={loaded.world} people={shown} framed={limited}
          camera={chosen.length ? null : savedView.value} {ringID} {selected} {lasso} above={() => selectionBar?.offsetHeight ?? 0}
          onSelect={select} onMove={moved} {onOpenPerson} onAddToGroup={(person) => (adding = person)}
          onUnsupported={() => (drawable = false)} onFailed={fail} />
      {/if}
      {#if listShown}
        {@const title = selecting ? `${selected.length.toLocaleString()} selected` : drawable ? 'People in view' : 'People'}
        <aside class="map-page__list" aria-label={title} bind:this={list}
          onfocusin={() => (listFocused = true)} onfocusout={() => (listFocused = false)}>
          <h2>{title}</h2>
          <VirtualList items={rows} rowKey={(person) => person.id} itemHeight={rowHeight.height ?? 52} ariaLabel={title}
            bind:activeIndex={() => rows.findIndex((person) => person.id === activeID), (index) => (activeID = rows[index]?.id ?? null)}
            onactivate={choose} row={personRow} />
        </aside>
      {/if}
    {/if}
  </div>
  {#if adding}
    <!-- Live people, so that a second try leaves out people a reload dropped. -->
    {@const who = adding}
    <AddToGroupDialog {client} people={who === 'selection' ? selected : everyone.filter((person) => person.id === who.id)}
      label={who === 'selection' ? summary : who.display_name}
      onstale={() => void load()} onclose={() => (adding = null)} />
  {/if}
</main>

<style>
  .map-page {
    display: flex;
    width: 100%;
    min-height: 0;
    flex: 1;
    flex-direction: column;
  }

  .map-page__header {
    display: flex;
    flex-direction: column;
    gap: var(--space-2);
    padding: var(--space-5) var(--page-gutter) var(--field-gap);
    border-bottom: 1px solid var(--border-default);
  }

  .map-page__actions {
    display: flex;
    flex-wrap: wrap;
    gap: var(--control-gap);
  }

  /* One height with and without the button or chip, so the map doesn't resize as they come and go. */
  .map-page__status {
    display: flex;
    min-height: var(--control-h);
    flex-wrap: wrap;
    align-items: center;
    gap: var(--control-gap);
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
  }

  .map-page__status p {
    margin: 0;
    overflow-wrap: anywhere;
  }

  /* Drawn as the buttons beside it are. */
  .map-page__actions :global(.map-page__select) {
    --kit-menu-trigger-px: 14px;
    font-size: var(--font-size-md);
    font-weight: var(--font-weight-medium, 500);
  }

  .map-page__actions :global(.map-page__select--on) {
    border-color: var(--accent-blue);
    background: color-mix(in srgb, var(--accent-blue) 14%, transparent);
    color: var(--accent-blue);
  }

  .map-page__selection,
  .map-page__selection-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: center;
    gap: var(--control-gap);
  }

  /* Centred over the top of the map column, above the pins and below the cards, so it never resizes the map. */
  .map-page__selection {
    position: absolute;
    z-index: 2;
    top: var(--space-3);
    right: var(--space-3);
    left: var(--space-3);
    width: fit-content;
    margin-inline: auto;
    padding: var(--space-2) var(--space-3);
    grid-area: 1 / 1 / 2 / 2;
    font-size: var(--font-size-sm);
  }

  .map-page__count {
    font-weight: var(--font-weight-semibold, 600);
  }

  .map-page__body {
    position: relative;
    display: grid;
    min-height: 0;
    flex: 1;
    grid-template-columns: minmax(0, 1fr);
    grid-template-rows: minmax(0, 1fr);
  }

  .map-page__body--split {
    grid-template-columns: minmax(0, 1fr) 320px;
  }

  .map-page__list {
    display: flex;
    min-width: 0;
    min-height: 0;
    flex-direction: column;
    background: var(--bg-surface);
  }

  .map-page__body--split .map-page__list {
    border-left: 1px solid var(--border-default);
  }

  h2 {
    margin: 0;
    padding: var(--pane-pad-y) var(--space-pane);
    font-size: var(--font-size-md);
  }

  .map-page__list :global(.kit-virtual-list) {
    flex: 1;
  }

  .row {
    display: flex;
    height: var(--person-list-item-h);
    box-sizing: border-box;
    align-items: center;
    gap: var(--space-box);
    padding: 0 var(--space-pane);
    cursor: pointer;
  }

  .row:hover {
    background: var(--bg-surface-hover);
  }

  .row__text {
    display: flex;
    min-width: 0;
    flex-direction: column;
  }

  .row__name,
  .row__detail {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .row__name {
    font-weight: var(--font-weight-semibold, 600);
  }

  .row__detail {
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
  }

  .row__overdue {
    color: var(--status-warning-ink);
  }

  @media (max-width: 899px) {
    .map-page__body--split {
      grid-template-columns: minmax(0, 1fr);
      grid-template-rows: minmax(0, 55fr) minmax(0, 45fr);
    }

    .map-page__body--split .map-page__list {
      border-top: 1px solid var(--border-default);
      border-left: 0;
    }
  }
</style>
