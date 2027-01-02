<script lang="ts">
  import { Button, escapeLayer } from '@kenn-io/kit-ui';
  import Check from '@lucide/svelte/icons/check';
  import type { Feature, FeatureCollection, Point } from 'geojson';
  import {
    GPUInitializationError, Map as MapLibreMap, MercatorCoordinate, Popup, setWorkerUrl, type GeoJSONSource,
  } from 'maplibre-gl';
  import workerURL from 'maplibre-gl/dist/maplibre-gl-worker.mjs?worker&url';
  import { onMount, tick } from 'svelte';
  import '../../map/maplibre.css';
  import type { PlacedPerson } from '../../api/generated/models/placedPerson';
  import { frame, listOrder, placeName, urgentFact, type Bounds, type Camera } from '../../map/view';
  import IdentityAvatar from '../common/IdentityAvatar.svelte';

  const CLOSEST_ZOOM = 16;
  const FIT_ZOOM = 7;
  const FIT_PADDING = 48;
  const PREVIEWED = 5;
  const LISTED = 50;
  /** A drag narrower or shorter than this is a click, as MapLibre's click tolerance has it. */
  const DRAG = 3;
  /** The closest two points of a lasso, which keeps its path short. */
  const SPACING = 4;
  const COLORS = [
    ['sea', 'background-color', '--bg-inset'],
    ['land', 'fill-color', '--bg-surface'],
    ['borders', 'line-color', '--border-default'],
  ] as const;

  interface Group {
    key: string;
    ids: number[];
    cluster?: number;
    longitude: number;
    latitude: number;
  }

  /** A point in the map's pixels. */
  type Pixel = { x: number; y: number };

  /** The one open card. A held card was chosen, so pointing at its own pin leaves it alone. */
  type Card = { longitude: number; latitude: number; held: boolean } &
    ({ kind: 'person'; id: number } | { kind: 'preview' | 'list'; ids: number[] });

  interface Props {
    world: FeatureCollection;
    people: PlacedPerson[];
    /** The view to open on; without one the map fits `framed`. */
    camera: Camera | null;
    framed: PlacedPerson[];
    /** The person whose pin or group to ring. */
    ringID: number | null;
    /** The selected people, whose pins are marked, also those the filter hides. */
    selected: PlacedPerson[];
    /** Whether a drag draws a free shape instead of moving the map. */
    lasso: boolean;
    /** The height of what lies over the map's top, which a framing keeps people below. */
    above: () => number;
    onSelect: (ids: number[]) => void;
    onMove: (bounds: Bounds, camera: Camera) => void;
    onOpenPerson: (id: number) => void;
    onAddToGroup: (person: PlacedPerson) => void;
    onUnsupported: () => void;
    onFailed: () => void;
  }

  let {
    world, people, camera, framed, ringID, selected, lasso, above, onSelect, onMove, onOpenPerson, onAddToGroup,
    onUnsupported, onFailed,
  }: Props = $props();

  let host: HTMLDivElement;
  let pinLayer: HTMLDivElement;
  let cardBody: HTMLDivElement;
  let map = $state.raw<MapLibreMap>();
  /** Set once the style is up, so people who change while it loads are still drawn. */
  let source = $state.raw<GeoJSONSource>();
  let popup: Popup | undefined;
  let groups = $state.raw<Group[]>([]);
  let groupsSignature = '';
  /** Counts camera changes, so pin positions follow the map. */
  let moves = $state(0);
  /** The zoom that splits each group. Past the closest zoom none does, so choosing it lists its people. */
  let splits = $state<Record<string, number>>({});
  let card = $state.raw<Card | null>(null);
  let focusedKey = $state<string | null>(null);
  /** The shape being drawn by the lasso. */
  let stroke = $state.raw<Pixel[] | null>(null);
  // Set while focus returns to a pin, which must not reopen the card just closed.
  let returningFocus = false;

  const byID = $derived(new Map(people.map((person) => [person.id, person])));
  const selectedByID = $derived(new Map(selected.map((person) => [person.id, person])));

  /** A card's person, who may be selected and hidden by the filter. */
  function find(id: number): PlacedPerson | undefined {
    return byID.get(id) ?? selectedByID.get(id);
  }

  function members(ids: number[]): PlacedPerson[] {
    return ids.flatMap((id) => byID.get(id) ?? []).sort(listOrder);
  }

  /** The copy of a longitude nearest the middle of the map, which does not wrap it for us. */
  function near(longitude: number): number {
    return longitude + 360 * Math.round((map!.getCenter().lng - longitude) / 360);
  }

  // Sorted apart from the pins, which are placed again on every camera change.
  const grouped = $derived(groups.flatMap((group) => {
    const inside = members(group.ids);
    const picked = inside.filter((person) => selectedByID.has(person.id)).length;
    return inside.length ? [{ ...group, members: inside, picked }] : [];
  }));

  const pins = $derived.by(() => {
    void moves;
    if (!map) return [];
    const { clientWidth, clientHeight } = map.getContainer();
    return grouped.flatMap((group) => {
      const { x, y } = map!.project([near(group.longitude), group.latitude]);
      // A focused pin stays while the keyboard pans it past the edge.
      const visible = x >= 0 && x <= clientWidth && y >= 0 && y <= clientHeight;
      return visible || group.key === focusedKey ? [{ ...group, x, y }] : [];
    });
  });

  const cardPerson = $derived(card?.kind === 'person' ? find(card.id) : undefined);
  const cardMembers = $derived(card && card.kind !== 'person' ? members(card.ids) : []);

  function collection(shown: PlacedPerson[]): FeatureCollection {
    return {
      type: 'FeatureCollection',
      features: shown.map((person): Feature => ({
        type: 'Feature',
        properties: { id: person.id },
        geometry: { type: 'Point', coordinates: [person.longitude, person.latitude] },
      })),
    };
  }

  async function splittingZoom(group: Group): Promise<number> {
    return splits[group.key] ??= await map!.getSource<GeoJSONSource>('people')!.getClusterExpansionZoom(group.cluster!);
  }

  /** Reads the groups MapLibre made. A group is keyed by its members, so its pin survives a redraw. */
  function readGroups(): void {
    if (!map?.getSource('people') || !map.isSourceLoaded('people')) return;
    const found: Group[] = [];
    const seen = new Set<number>();
    for (const feature of map.querySourceFeatures('people')) {
      const properties = feature.properties;
      const ids = properties.cluster
        ? String(properties.ids).split(',').filter(Boolean).map(Number).sort((a, b) => a - b)
        : [Number(properties.id)];
      // Neighboring tiles repeat a feature.
      if (ids.some((id) => seen.has(id))) continue;
      ids.forEach((id) => seen.add(id));
      const [longitude, latitude] = (feature.geometry as Point).coordinates as [number, number];
      found.push({ key: ids.join(','), ids, cluster: properties.cluster ? Number(properties.cluster_id) : undefined, longitude, latitude });
    }
    // West to east, so Tab crosses the map and a redraw never reorders a focused pin.
    found.sort((a, b) => a.longitude - b.longitude || a.latitude - b.latitude || a.ids[0]! - b.ids[0]!);
    // Zooming in sharpens the coordinates, which tiles round, so they are part of what changed.
    const signature = found.map((group) => `${group.key}:${group.cluster ?? ''}:${group.longitude},${group.latitude}`).join(';');
    if (signature === groupsSignature) return;
    groupsSignature = signature;
    const focused = document.activeElement?.closest<HTMLElement>('[data-pin]');
    if (focused && pinLayer.contains(focused) && !found.some((group) => group.key === focused.dataset.pin)) focusMap();
    groups = found;
    for (const group of found) {
      // A redraw can retire the group before the answer arrives.
      if (group.cluster !== undefined) void splittingZoom(group).catch(() => undefined);
    }
  }

  function focusMap(): void {
    map?.getCanvas().focus({ preventScroll: true });
  }

  /** The pin or group that holds the card's person or people. */
  function cardPin(current: Card | null = card): HTMLElement | null {
    if (!current) return null;
    const id = current.kind === 'person' ? current.id : current.ids[0]!;
    const key = groups.find((group) => group.ids.includes(id))?.key;
    return key === undefined ? null : pinLayer.querySelector<HTMLElement>(`[data-pin="${key}"]`);
  }

  function point(pin: Group): void {
    // A card in use keeps its person, as does a chosen one while its own pin is pointed at.
    if (cardBody.contains(document.activeElement) || (card?.held && pin.ids.includes(card.kind === 'person' ? card.id : card.ids[0]!))) return;
    const { longitude, latitude } = pin;
    card = pin.ids.length === 1
      ? { kind: 'person', id: pin.ids[0]!, longitude, latitude, held: false }
      : { kind: 'preview', ids: pin.ids, longitude, latitude, held: false };
  }

  async function focusCard(): Promise<void> {
    await tick();
    cardBody.querySelector<HTMLElement>('button')?.focus({ preventScroll: true });
  }

  function openPerson(person: PlacedPerson, center = false): void {
    const { id, longitude, latitude } = person;
    card = { kind: 'person', id, longitude, latitude, held: true };
    void focusCard();
    void makeRoom(person, center);
  }

  /** A short map can leave a chosen card no room above or below its person, so the map moves to make some. */
  async function makeRoom(person: PlacedPerson, center: boolean): Promise<void> {
    await tick();
    if (!map) return;
    // The popup and its 16px offset, clear of the edge.
    const room = (popup?.getElement()?.offsetHeight ?? 0) + 20;
    const { clientHeight } = map.getContainer();
    const at: [number, number] = [near(person.longitude), person.latitude];
    const { y } = map.project(at);
    if (!center && (y >= room || clientHeight - y >= room)) return;
    const below = Math.max(0, room - clientHeight / 2);
    // The map stops at the world's edge, so it zooms until the world above the person is as tall as the card.
    const zoom = below
      ? Math.max(map.getZoom(), Math.log2(room / (512 * MercatorCoordinate.fromLngLat(at).y)))
      : map.getZoom();
    map.easeTo({ center: at, offset: [0, below], zoom });
  }

  function pinName(pin: (typeof pins)[number]): string {
    const person = pin.members[0]!;
    if (pin.ids.length === 1) {
      return `${person.display_name}${person.days_overdue != null ? ', overdue' : ''}${pin.picked ? ', selected' : ''}`;
    }
    const split = splits[pin.key];
    const count = `${pin.members.length} people${split !== undefined && split > CLOSEST_ZOOM ? ' here' : ''}`;
    const action = split === undefined ? '' : split > CLOSEST_ZOOM ? ', list them' : ', zoom in';
    return `${count}${pin.picked ? `, ${pin.picked} selected` : ''}${action}`;
  }

  async function choose(pin: (typeof pins)[number]): Promise<void> {
    if (pin.cluster === undefined) {
      openPerson(pin.members[0]!);
      return;
    }
    const zoom = await splittingZoom(pin);
    if (zoom > CLOSEST_ZOOM) {
      // The members share a spot, and theirs is exact where the pin's is rounded.
      const { longitude, latitude } = pin.members[0]!;
      card = { kind: 'list', ids: pin.ids, longitude, latitude, held: true };
      void focusCard();
      void makeRoom(pin.members[0]!, false);
      return;
    }
    card = null;
    focusMap();
    map!.easeTo({ center: [near(pin.longitude), pin.latitude], zoom });
  }

  /** Closes the card once neither the pointer nor focus is on it or its pin. */
  function release(event: PointerEvent | FocusEvent): void {
    if (!card) return;
    const anchor = cardPin();
    const shown = popup?.getElement();
    const within = (node: EventTarget | null) => node instanceof Node && Boolean(anchor?.contains(node) || shown?.contains(node));
    const next = event.relatedTarget;
    if (within(next)) return;
    if (event.type === 'focusout') {
      if (!next || anchor?.matches(':hover') || shown?.matches(':hover')) return;
    } else if (within(document.activeElement)) return;
    card = null;
  }

  /** Closes the card on Esc, wherever focus is, and returns focus to its pin if the card or pin had it. */
  function dismiss(): void {
    const anchor = cardPin();
    const focused = anchor?.contains(document.activeElement) || cardBody.contains(document.activeElement);
    card = null;
    if (!focused) return;
    returningFocus = true;
    if (anchor) anchor.focus({ preventScroll: true });
    else focusMap();
    returningFocus = false;
  }

  /** Closes the card first, as the dialog lies outside the map, and leaves focus on the pin for it to return to. */
  function addToGroup(event: MouseEvent, person: PlacedPerson): void {
    // Safari doesn't focus a pressed button, and only focus in the card moves to the pin.
    (event.currentTarget as HTMLElement).focus();
    dismiss();
    onAddToGroup(person);
  }

  /** Passes on everyone a shape holds. It tests people, not pins, so those in groups and at shared points count. */
  function enclose(shape: Pixel[]): void {
    const { clientWidth, clientHeight } = map!.getContainer();
    const across = shape.map(({ x }) => x);
    const down = shape.map(({ y }) => y);
    // Only what is on the map was shaded.
    const left = Math.max(0, Math.min(...across));
    const right = Math.min(clientWidth, Math.max(...across));
    const top = Math.max(0, Math.min(...down));
    const bottom = Math.min(clientHeight, Math.max(...down));
    if (right - left < DRAG || bottom - top < DRAG) return;
    const path = new Path2D();
    for (const { x, y } of shape) path.lineTo(x, y);
    // Filled by the nonzero rule, as the drawn shape is, so a loop that overlaps itself keeps what is inside.
    const context = document.createElement('canvas').getContext('2d')!;
    // The map never tilts or turns, and repeats the world at this many pixels.
    const repeat = 512 * 2 ** map!.getZoom();
    const inside = people.filter((person) => {
      const { x, y } = map!.project([person.longitude, person.latitude]);
      if (y < top || y > bottom) return false;
      for (let at = x + repeat * Math.ceil((left - x) / repeat); at <= right; at += repeat) {
        if (context.isPointInPath(path, at, y)) return true;
      }
      return false;
    });
    onSelect(inside.map((person) => person.id));
  }

  function pointOnMap({ clientX, clientY }: MouseEvent): Pixel {
    const { left, top } = host.getBoundingClientRect();
    return { x: clientX - left, y: clientY - top };
  }

  function extend(event: MouseEvent): void {
    if (!stroke) return;
    const next = pointOnMap(event);
    const last = stroke[stroke.length - 1]!;
    if (Math.hypot(next.x - last.x, next.y - last.y) >= SPACING) stroke = [...stroke, next];
  }

  function finish(event: MouseEvent): void {
    if (!stroke || event.button !== 0) return;
    const shape = [...stroke, pointOnMap(event)];
    stroke = null;
    enclose(shape);
  }

  /** Centers the map on a person and opens their card. */
  export function show(id: number): void {
    const person = find(id);
    if (person) openPerson(person, true);
  }

  /**
   * Frames these people: the densest stretch when they are spread wider than the map can show. The map zooms in no
   * further than `maxZoom`, and they stay below what lies over its top unless it is too short for that.
   */
  export function fit(shown: PlacedPerson[] = people, animate = true, maxZoom = FIT_ZOOM): void {
    if (!map) return;
    // At the farthest zoom a wider box stays centred and spills into the padding, so only a pin's 32px face needs room.
    const degrees = 360 * (map.getContainer().clientWidth - 32) / (512 * 2 ** map.getMinZoom());
    const box = frame(shown, Math.max(0, Math.min(360, degrees)));
    const covered = above();
    const top = map.getContainer().clientHeight > covered + 2 * FIT_PADDING ? covered + FIT_PADDING : FIT_PADDING;
    const padding = { top, right: FIT_PADDING, bottom: FIT_PADDING, left: FIT_PADDING };
    if (box) map.fitBounds([[box[0], box[1]], [box[2], box[3]]], { padding, maxZoom, animate });
  }

  // The farthest zoom, where the world is as tall as the map, so no one is cut off north or south.
  function farthestZoom(): number {
    return Math.log2(Math.max(host.clientHeight, 1) / 512);
  }

  /** A theme token's computed color, which MapLibre parses as the shipped themes write them. */
  function themeColor(token: string): string {
    host.style.color = `var(${token})`;
    const color = getComputedStyle(host).color;
    host.style.color = '';
    return color;
  }

  onMount(() => {
    setWorkerUrl(workerURL);
    const colors = () => COLORS.map(([layer, property, token]) => [layer, property, themeColor(token)] as const);
    const [sea, land, borders] = colors().map(([, , color]) => color);
    let instance: MapLibreMap;
    try {
      instance = new MapLibreMap({
        container: host,
        style: {
          version: 8,
          sources: {
            world: { type: 'geojson', data: world },
            people: {
              type: 'geojson',
              data: collection([]),
              cluster: true,
              clusterRadius: 48,
              clusterMaxZoom: CLOSEST_ZOOM,
              maxzoom: CLOSEST_ZOOM + 2,
              clusterProperties: {
                ids: [['concat', ['accumulated'], ['get', 'ids']], ['concat', ['to-string', ['get', 'id']], ',']],
              },
            },
          },
          layers: [
            { id: 'sea', type: 'background', paint: { 'background-color': sea! } },
            { id: 'land', type: 'fill', source: 'world', filter: ['==', ['geometry-type'], 'Polygon'], paint: { 'fill-color': land! } },
            { id: 'borders', type: 'line', source: 'world', paint: { 'line-color': borders! } },
            // MapLibre loads no tiles for a source without a visible layer, so it would have no groups to read.
            { id: 'people', type: 'circle', source: 'people', paint: { 'circle-opacity': 0, 'circle-radius': 1 } },
          ],
        },
        center: camera ? [camera[0], camera[1]] : [0, 20],
        zoom: camera ? camera[2] : farthestZoom(),
        minZoom: farthestZoom(),
        maxZoom: CLOSEST_ZOOM,
        attributionControl: false,
        trackResize: false,
        dragRotate: false,
        pitchWithRotate: false,
        touchPitch: false,
        // Shift-drag selects the people in the box instead of zooming to it.
        boxZoom: {
          boxZoomEnd: (_, start, end) => enclose([start, { x: end.x, y: start.y }, end, { x: start.x, y: end.y }]),
        },
        locale: { 'Map.Title': 'World map' },
      });
    } catch (error) {
      if (error instanceof GPUInitializationError) onUnsupported();
      else onFailed();
      return;
    }
    instance.touchZoomRotate.disableRotation();
    instance.keyboard.disableRotation();
    instance.getCanvasContainer().append(pinLayer);
    popup = new Popup({ className: 'map-popup', closeButton: false, closeOnClick: false, focusAfterOpen: false, maxWidth: 'none', offset: 16 })
      .setDOMContent(cardBody);

    const report = () => {
      const [[west, south], [east, north]] = instance.getBounds().toArray() as [[number, number], [number, number]];
      const center = instance.getCenter().wrap();
      onMove([west, south, east, north], [center.lng, center.lat, instance.getZoom()]);
    };
    const paint = () => {
      for (const [layer, property, color] of colors()) instance.setPaintProperty(layer, property, color);
    };
    const theme = new MutationObserver(() => { if (instance.getLayer('borders')) paint(); });
    theme.observe(document.documentElement, { attributes: true, attributeFilter: ['class', 'data-kit-theme', 'style'] });
    instance.on('load', () => { source = instance.getSource('people'); });
    instance.on('error', (event) => {
      console.error(event.error);
      if (!source) onFailed();
    });
    instance.on('move', () => {
      moves++;
      // A shape is in screen pixels, so one being drawn goes when the map moves under it.
      stroke = null;
      if (instance.boxZoom.isActive()) instance.boxZoom.reset();
    });
    instance.on('moveend', report);
    instance.on('idle', readGroups);
    instance.on('click', (event) => {
      if (!pinLayer.contains(event.originalEvent.target as Node)) card = null;
    });
    instance.on('mousedown', (event) => {
      const press = event.originalEvent;
      if (pinLayer.contains(press.target as Node)) {
        // A pin opens on a click, so no box starts on it.
        if (press.shiftKey) event.preventDefault();
        return;
      }
      if (!lasso || press.button !== 0 || press.shiftKey || press.ctrlKey || press.metaKey || press.altKey) return;
      // Keeps the map still. The press still focuses the map, and MapLibre's stylesheet stops it selecting text.
      event.preventDefault();
      card = null;
      stroke = [event.point];
    });
    // Esc drops the box alone, not what the key would close next.
    instance.on('boxzoomcancel', (event) => event.originalEvent.preventDefault());
    const sized = new ResizeObserver(() => {
      if (!host.clientWidth || !host.clientHeight) return;
      instance.resize();
      instance.setMinZoom(farthestZoom());
    });
    sized.observe(host);
    map = instance;
    if (!camera) fit(framed, false);
    report();

    return () => {
      sized.disconnect();
      theme.disconnect();
      popup?.remove();
      instance.remove();
    };
  });

  $effect(() => {
    source?.setData(collection(people));
  });

  $effect(() => {
    if (!lasso) stroke = null;
  });

  // A hover card goes with its pin, a chosen one with its person, and a group's card with its group.
  $effect(() => {
    if (!card) return;
    const gone = card.kind === 'person'
      ? !(card.held ? find(card.id) : byID.get(card.id))
      : !groups.some((group) => group.key === (card as { ids: number[] }).ids.join(','));
    if (gone) card = null;
  });

  $effect(() => {
    const current = card;
    void moves;
    if (!map || !popup) return;
    if (!current) {
      popup.remove();
      return;
    }
    popup.setLngLat([near(current.longitude), current.latitude]);
    if (!popup.isOpen()) popup.addTo(map);
  });
</script>

<svelte:window onmousemove={extend} onmouseup={finish} onblur={() => (stroke = null)} />

<div class="map-canvas" class:map-canvas--lasso={lasso}>
  <div class="host" bind:this={host}></div>
  {#if stroke}
    <!-- Over the map while drawing, so neither the wheel nor a pin's hover card gets in the way. -->
    <svg class="lasso" aria-hidden="true">
      <path d={`M${stroke.map(({ x, y }) => `${x} ${y}`).join('L')}Z`} />
    </svg>
  {/if}
  <p class="credits">Map data: Natural Earth, GeoNames</p>
  <!-- MapLibre moves these two into the map, which owns where they sit. -->
  <div hidden>
    <div class="pins" bind:this={pinLayer}>
      {#each pins as pin (pin.key)}
        {@const person = pin.members[0]!}
        <button
          type="button"
          class="pin"
          class:pin--ringed={ringID !== null && pin.ids.includes(ringID)}
          data-pin={pin.key}
          style:transform={`translate(${Math.round(pin.x)}px, ${Math.round(pin.y)}px) translate(-50%, -50%)`}
          aria-label={pinName(pin)}
          onpointerenter={() => point(pin)}
          onpointerleave={release}
          onfocus={() => { focusedKey = pin.key; if (!returningFocus) point(pin); }}
          onblur={() => { focusedKey = null; }}
          onfocusout={release}
          onclick={() => void choose(pin)}
        >
          {#if pin.ids.length === 1}
            <span class="face">
              <IdentityAvatar label={person.display_name} seed={`person:${person.id}`} size={32} />
              {#if person.days_overdue != null}<span class="overdue-dot" aria-hidden="true"></span>{/if}
              {#if pin.picked}<span class="selected-check" aria-hidden="true"><Check size={10} strokeWidth={4} /></span>{/if}
            </span>
          {:else}
            <span class="total" data-mono>{pin.picked ? `${pin.picked}/` : ''}{pin.members.length}</span>
          {/if}
        </button>
      {/each}
    </div>

    <!-- svelte-ignore a11y_no_static_element_interactions (leaving the card is handled for the controls inside it) -->
    <div bind:this={cardBody} onpointerleave={release} onfocusout={release}>
      {#if cardPerson}
        <div class="card kit-popover-card" role="group" aria-label={cardPerson.display_name} {@attach (node) => escapeLayer(dismiss, node)}>
          <strong>{cardPerson.display_name}</strong>
          {#if cardPerson.organizations.length}<span class="muted clamped">{cardPerson.organizations.join(', ')}</span>{/if}
          <span class="muted clamped">{placeName(cardPerson)}{#if cardPerson.pin_source === 'town_center'}{' · town center'}{/if}</span>
          <span class:overdue={cardPerson.days_overdue != null}>{urgentFact(cardPerson)}</span>
          <div class="card-action">
            <Button size="sm" tone="info" surface="solid" label="Open person" onclick={() => onOpenPerson(cardPerson.id)} />
            <Button size="sm" surface="outline" label="Add to group" onclick={(event) => addToGroup(event, cardPerson)} />
          </div>
        </div>
      {:else if card && card.kind !== 'person'}
        <div class="card kit-popover-card" role="group" aria-label={`${cardMembers.length} people`} {@attach (node) => escapeLayer(dismiss, node)}>
          <strong>{cardMembers.length} people</strong>
          {#if card.kind === 'preview'}
            <ul>
              {#each cardMembers.slice(0, PREVIEWED) as person (person.id)}<li class="preview-name">{person.display_name}</li>{/each}
            </ul>
            {#if cardMembers.length > PREVIEWED}<span class="muted">and {cardMembers.length - PREVIEWED} more</span>{/if}
          {:else}
            <ul class="names" style:max-height={`${Math.max(96, (map?.getContainer().clientHeight ?? 0) / 2 - 88)}px`}>
              {#each cardMembers.slice(0, LISTED) as person (person.id)}
                <li><button type="button" class="name kit-control-states" onclick={() => openPerson(person)}>{person.display_name}</button></li>
              {/each}
            </ul>
            {#if cardMembers.length > LISTED}<span class="muted">and {cardMembers.length - LISTED} more</span>{/if}
          {/if}
        </div>
      {/if}
    </div>
  </div>
</div>

<style>
  .map-canvas {
    position: relative;
    display: flex;
    min-width: 0;
    min-height: 0;
    flex: 1;
    flex-direction: column;
  }

  .host {
    min-height: 0;
    flex: 1;
  }

  /* MapLibre's stylesheet sets its own type on the container. */
  .map-canvas :global(.maplibregl-map) {
    font: inherit;
  }

  .map-canvas :global(.maplibregl-canvas:focus-visible) {
    outline: var(--focus-ring);
    outline-offset: -2px;
  }

  .lasso {
    position: absolute;
    z-index: var(--z-popover, 2);
    inset: 0;
    width: 100%;
    height: 100%;
    cursor: crosshair;
  }

  .lasso path {
    fill: color-mix(in srgb, var(--accent-blue) 15%, transparent);
    stroke: var(--accent-blue);
    stroke-width: 2px;
  }

  /* MapLibre's Shift-drag box, drawn as the lasso is and over the selection bar. */
  .map-canvas :global(.maplibregl-boxzoom) {
    z-index: 3;
    border: 2px solid var(--accent-blue);
    background: color-mix(in srgb, var(--accent-blue) 15%, transparent);
    opacity: 1;
  }

  /* A box drawn over a pin opens no card. */
  .map-canvas :global(.maplibregl-crosshair [data-pin]) {
    pointer-events: none;
  }

  .map-canvas--lasso :global(.maplibregl-canvas-container.maplibregl-interactive) {
    cursor: crosshair;
  }

  .credits {
    position: absolute;
    bottom: 0;
    left: 0;
    margin: 0;
    padding: var(--space-1) var(--space-3);
    background: var(--bg-surface);
    border-start-end-radius: var(--radius-sm);
    color: var(--text-muted);
    font-size: var(--font-size-2xs);
    pointer-events: none;
  }

  /* A 44px touch area around a 32px face. */
  .pin {
    position: absolute;
    top: 0;
    left: 0;
    display: grid;
    width: 44px;
    height: 44px;
    padding: 0;
    place-items: center;
    border: 0;
    background: none;
    color: var(--text-primary);
    font: inherit;
    cursor: pointer;
  }

  .pin:focus-visible {
    z-index: 1;
    outline: none;
  }

  /* The avatar's tint is translucent, so a surface behind it keeps coasts from showing through. */
  .face {
    position: relative;
    display: flex;
    border-radius: 27%;
    background: var(--bg-surface);
    box-shadow: 0 0 0 1px var(--border-default), var(--shadow-md);
  }

  .total {
    display: grid;
    box-sizing: border-box;
    min-width: 32px;
    height: 32px;
    padding: 0 var(--space-2);
    place-items: center;
    border: 2px solid var(--accent-blue);
    border-radius: 999px;
    background: var(--bg-surface);
    box-shadow: var(--shadow-md);
    font-size: var(--font-size-sm);
    font-weight: var(--font-weight-semibold, 600);
  }

  .pin--ringed {
    z-index: 1;
  }

  .pin--ringed :is(.face, .total),
  .pin:focus-visible :is(.face, .total) {
    outline: var(--focus-ring);
    outline-offset: 2px;
  }

  .overdue-dot {
    position: absolute;
    top: -3px;
    right: -3px;
    width: 9px;
    height: 9px;
    border: 2px solid var(--bg-surface);
    border-radius: 999px;
    background: var(--status-warning-ink);
  }

  .selected-check {
    position: absolute;
    right: -5px;
    bottom: -5px;
    display: grid;
    width: 14px;
    height: 14px;
    place-items: center;
    border: 1px solid var(--bg-surface);
    border-radius: 999px;
    background: var(--accent-blue);
    color: var(--bg-surface);
  }

  /* The card below draws the chrome; the popup only places it. */
  :global(.map-popup.maplibregl-popup) {
    z-index: var(--z-popover, 2);
  }

  :global(.map-popup .maplibregl-popup-content) {
    padding: 0;
    background: none;
    box-shadow: none;
  }

  /* The tip reaches the pin, so the pointer can move from one into the card. */
  :global(.map-popup .maplibregl-popup-tip) {
    pointer-events: auto;
  }

  :global(.map-popup[class*='anchor-top'] .maplibregl-popup-tip) {
    border-bottom-color: var(--border-popover);
  }

  :global(.map-popup[class*='anchor-bottom'] .maplibregl-popup-tip) {
    border-top-color: var(--border-popover);
  }

  :global(.map-popup.maplibregl-popup-anchor-left .maplibregl-popup-tip) {
    border-right-color: var(--border-popover);
  }

  :global(.map-popup.maplibregl-popup-anchor-right .maplibregl-popup-tip) {
    border-left-color: var(--border-popover);
  }

  .card {
    display: flex;
    box-sizing: border-box;
    min-width: 180px;
    max-width: 280px;
    padding: var(--space-box);
    flex-direction: column;
    gap: var(--space-2);
    color: var(--text-primary);
    font-size: var(--font-size-sm);
    overflow-wrap: anywhere;
    text-align: left;
  }

  .muted {
    color: var(--text-secondary);
  }

  /* Long organizations and addresses would push Open person off a short map. */
  .clamped {
    display: -webkit-box;
    overflow: hidden;
    -webkit-box-orient: vertical;
    -webkit-line-clamp: 2;
    line-clamp: 2;
  }

  .overdue {
    color: var(--status-warning-ink);
    font-weight: var(--font-weight-semibold, 600);
  }

  .card-action {
    display: flex;
    flex-wrap: wrap;
    gap: var(--control-gap);
    margin-top: var(--space-2);
  }

  ul {
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .preview-name {
    color: var(--text-secondary);
  }

  /* Pulled out by the buttons' padding, so names align with the heading. */
  .names {
    margin: 0 calc(-1 * var(--space-3));
    overflow-y: auto;
  }

  .name {
    display: block;
    width: 100%;
    padding: var(--space-2) var(--space-3);
    border: 0;
    border-radius: var(--radius-sm);
    background: none;
    color: var(--text-primary);
    font: inherit;
    text-align: left;
    cursor: pointer;
  }

  .name:hover {
    background: var(--bg-surface-hover);
  }

  .name:focus-visible {
    outline: var(--focus-ring);
    outline-offset: -2px;
  }
</style>
