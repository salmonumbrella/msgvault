<script lang="ts">
  import { Button, SearchInput } from '@kenn-io/kit-ui';
  import type { FeatureCollection } from 'geojson';
  import { onDestroy, onMount, tick } from 'svelte';
  import { getPersonStructuredProfile, listMapPeople, patchPersonStructuredProfile, searchMapPlaces } from '../../api/generated/api/api';
  import type { APIClient } from '../../api/client';
  import type { PersonAddress, PlacedPerson, UnplacedPerson } from '../../api/generated/models';
  import { errorMessage } from '../../api/session.svelte';
  import { geoURI, townText, withPin } from '../../map/pin-edit';
  import Dialog from '../common/Dialog.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import type PinMapComponent from './PinMap.svelte';

  type Point = { lng: number; lat: number };

  interface Props {
    client: APIClient;
    /** Someone on the map, or someone the map couldn't place. */
    person: PlacedPerson | UnplacedPerson;
    world: FeatureCollection;
    PinMap: typeof PinMapComponent;
    onClose: () => void;
    onSaved: (id: number) => void;
  }

  let { client, person, world, PinMap, onClose, onSaved }: Props = $props();

  const findID = $props.id();
  let fresh = $state.raw<PlacedPerson | UnplacedPerson>();
  const current = $derived(fresh ?? person);
  const placed = $derived('longitude' in current ? (current as PlacedPerson) : null);
  const start = $derived(placed ? { lng: placed.longitude, lat: placed.latitude } : null);
  const request = new AbortController();

  /** Undefined until read, and null when the person has no address any more. */
  let address = $state.raw<PersonAddress | null>();
  /** The revision the dialog opened on, so an edit made since is never overwritten. */
  let revision = '';
  let loadError = $state('');
  // Where the pin is now.
  let moved = $state.raw<Point | null>(null);
  const point = $derived(moved ?? start);
  let find = $state('');
  /** The matched town, or why there is none. */
  let found = $state('');
  let finding = $state(false);
  let searches = 0;
  let working = $state<'save' | 'remove' | null>(null);
  let conflict = $state(false);
  let saveError = $state('');
  let noMap = $state('');
  let pinMap = $state<PinMapComponent>();
  let content = $state<HTMLElement>();

  const changed = $derived(point !== null && (!start || geoURI(point) !== geoURI(start)));
  const coordinates = $derived(point
    ? geoURI(point).slice('geo:'.length).split(',').map((part) => Number(part).toFixed(4)).join(', ')
    : 'No location yet');
  const removable = $derived(Boolean(address) && placed?.pin_source === 'saved_point');

  async function load(): Promise<void> {
    loadError = '';
    const fallback = "Can't load the address.";
    try {
      const options = { ...client, signal: request.signal };
      const { data, error, response } = await getPersonStructuredProfile({ id: person.id }, options);
      if (request.signal.aborted) return;
      if (!data) {
        loadError = errorMessage(error, fallback);
        return;
      }
      // Read the pin after the revision so any intervening edit fails If-Match.
      const map = await listMapPeople(options);
      if (request.signal.aborted) return;
      if (!map.data) {
        loadError = errorMessage(map.error, fallback);
        return;
      }
      fresh = map.data.people.find((row) => row.id === person.id) ?? map.data.unplaced.find((row) => row.id === person.id);
      revision = response.headers.get('ETag') ?? '';
      // The map places a person by their first postal address.
      address = fresh ? data.addresses.find((row) => row.address_kind === 'postal') ?? null : null;
      if (address && !placed) {
        find = address.locality
          ? [address.locality, address.region, address.country_name || address.country_code].filter(Boolean).join(', ')
          : townText(current.address);
      }
    } catch (cause) {
      if (!request.signal.aborted) loadError = errorMessage(cause, fallback);
    }
  }

  function movePin(next: Point): void {
    // A search still on its way must not take the pin back.
    searches++;
    finding = false;
    found = '';
    moved = { lng: next.lng, lat: next.lat };
  }

  async function search(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    const q = find.trim();
    const asked = ++searches;
    const fallback = "Can't search places.";
    finding = true;
    found = '';
    try {
      const { data, error } = await searchMapPlaces({ q }, { ...client, signal: request.signal });
      if (asked !== searches) return;
      const place = data?.places[0];
      if (!data) found = errorMessage(error, fallback);
      else if (!place) found = 'Nothing found for that place';
      else {
        movePin({ lng: place.longitude, lat: place.latitude });
        found = `Pin moved to ${place.label}`;
        pinMap?.place(moved!);
      }
    } catch (cause) {
      if (asked === searches) found = errorMessage(cause, fallback);
    }
    if (asked === searches) finding = false;
  }

  /** Saves the point on the address, or without one removes the saved point. */
  async function write(kind: 'save' | 'remove', geo?: string): Promise<void> {
    if (!address) return;
    working = kind;
    saveError = '';
    const fallback = "Can't save the location.";
    try {
      const { data, error } = await patchPersonStructuredProfile(
        { id: person.id }, withPin(address, geo), { ...client, headers: { 'If-Match': revision } },
      );
      if (data) {
        onSaved(person.id);
        return;
      }
      if (error?.error === 'person_revision_conflict') {
        conflict = true;
      } else saveError = errorMessage(error, fallback);
    } catch (cause) {
      saveError = errorMessage(cause, fallback);
    }
    working = null;
    await tick();
    // A conflict turns the pressed button off, and the browser then drops its focus out of the dialog.
    const focused = document.activeElement;
    if (focused === document.body || focused?.matches(':disabled')) content?.closest('[role="dialog"]')?.querySelector('h2')?.focus();
  }

  onMount(() => { void load(); });
  onDestroy(() => request.abort());
</script>

{#snippet useAddress()}
  <Button label="Use address again" busy={working === 'remove'} disabled={conflict || working === 'save'} onclick={() => void write('remove')} />
{/snippet}

{#snippet problem()}
  {#if loadError}<InlineNotice message={loadError} actionLabel="Try again" onaction={() => void load()} />
  {:else if conflict}<InlineNotice message="This person changed since you opened the dialog. Close it and try again." />
  {:else if saveError}<InlineNotice message={saveError} />
  {/if}
{/snippet}

<Dialog title={placed ? 'Adjust pin' : 'Set location'} onclose={() => { if (!working) onClose(); }}
  primaryLabel={address === undefined ? undefined : 'Save'}
  onprimary={() => { if (point) void write('save', geoURI(point)); }}
  primaryDisabled={!address || !changed || finding || conflict || working !== null}
  busy={working === 'save'} cancelDisabled={working !== null}
  footerStart={removable ? useAddress : undefined} notice={problem}>
  <div class="adjust-pin" inert={working !== null} bind:this={content}>
    <p class="who">{person.display_name}{address ? ` · ${current.address}` : ''}</p>
    {#if address === undefined}
      {#if !loadError}<p role="status">Loading address…</p>{/if}
    {:else if address === null}
      <p role="status">This person no longer has an address.</p>
    {:else}
      <form onsubmit={search}>
        <label for={findID}>Find a place</label>
        <SearchInput id={findID} ariaLabel="Find a place" placeholder="" block bind:value={find} />
        <Button type="submit" label="Find" busy={finding} disabled={!find.trim()} />
      </form>
      <p class="found" role="status">{found}</p>
      {#if noMap}
        <p>{noMap} You can still set the location with Find a place.</p>
      {:else}
        <PinMap bind:this={pinMap} {world} label={`Pin for ${person.display_name}`} at={start}
          onMove={movePin} onUnavailable={(reason) => (noMap = reason)} />
      {/if}
      <p role="status" data-mono={point ? '' : undefined}>{coordinates}</p>
      {#if !noMap}<p class="hint">{point
        ? 'Drag the pin, click the map, or Tab to the pin and use arrow keys (Shift: faster).'
        : 'To add a pin, find a place or click the map.'}</p>{/if}
    {/if}
  </div>
</Dialog>

<style>
  .adjust-pin {
    display: flex;
    flex-direction: column;
    gap: var(--space-2);
    color: var(--text-primary);
    font-size: var(--font-size-sm);
  }

  p {
    margin: 0;
  }

  .who,
  .hint {
    color: var(--text-secondary);
  }

  form {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    align-items: center;
    gap: var(--control-gap);
  }

  /* As tall as the field beside it. */
  form :global(.kit-button) {
    align-self: stretch;
  }

  /* One line even when empty, so the map doesn't jump as a match is named. */
  .found {
    min-height: 1lh;
  }

  /* A wider break after the name and after the search and its match. */
  .who,
  .found {
    margin-bottom: var(--space-4);
  }
</style>
