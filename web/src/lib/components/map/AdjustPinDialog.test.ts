import { fireEvent, render, screen } from '@testing-library/svelte';
import { describe, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import type { PlacedPerson, UnplacedPerson } from '../../api/generated/models';
import { envelope, postalAddress } from '../../directory/entity-fixtures.test-support';
import AdjustPinDialog from './AdjustPinDialog.svelte';
import { placed } from './people.test-support';
import PinMap from './PinMap.test-support.svelte';

const address = (extra: Record<string, unknown> = {}) => postalAddress('1 Example Road', {
  person_id: 1, locality: 'Sintra', country_name: 'Portugal', envelope: envelope(40), ...extra,
});
const offMap: UnplacedPerson = { id: 1, display_name: 'Ana Example', address: '1 Example Road, Sintra, Portugal', reason: 'town_not_found' };
const onMap = placed(1, 'Ana Example', -9.3817, 38.8029, { address: offMap.address, pin_source: 'saved_point' });

interface Fixture {
  addresses?: unknown[];
  person?: PlacedPerson | UnplacedPerson;
  map?: () => Response;
  patch?: (match: string | null, revision: string) => Response;
  places?: unknown[] | Promise<unknown[]>;
}

function setup({ addresses = [address()], person = onMap, map, patch = () => Response.json({}), places = [] }: Fixture = {}) {
  const handlers = { onClose: vi.fn(), onSaved: vi.fn() };
  const writes: { match: string | null; body: any }[] = [];
  let revision = 7;
  const client = createAPIClient(async (input) => {
    const request = input as Request;
    if (request.url.includes('/map/places')) return Response.json({ places: await places });
    if (request.url.includes('/map/people')) {
      if (map) {
        revision++;
        return map();
      }
      return Response.json('longitude' in person ? { people: [person], unplaced: [] } : { people: [], unplaced: [person] });
    }
    if (request.method === 'PATCH') {
      const match = request.headers.get('If-Match');
      writes.push({ match, body: await request.json() });
      return patch(match, `"${revision}"`);
    }
    return Response.json({ addresses }, { headers: { ETag: `"${revision}"` } });
  });
  render(AdjustPinDialog, { client, person, world: { type: 'FeatureCollection', features: [] }, PinMap: PinMap as never, ...handlers });
  return { ...handlers, writes };
}

const button = (name: string) => screen.getByRole<HTMLButtonElement>('button', { name });
const press = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }));
const find = () => screen.getByRole<HTMLInputElement>('searchbox', { name: 'Find a place' });

describe('AdjustPinDialog', () => {
  it('shows a move between reads but cannot remove it with the earlier revision', async () => {
    const { writes } = setup({
      addresses: [address({ geo_uri: 'geo:38.8029,-9.3817' })],
      map: () => Response.json({ people: [{ ...onMap, latitude: 48, longitude: 2 }], unplaced: [] }),
      patch: (match, revision) => match === revision
        ? Response.json({})
        : Response.json({ error: 'person_revision_conflict', message: 'stale' }, { status: 409 }),
    });
    await screen.findByText('48.0000, 2.0000');
    await press('Use address again');
    expect(await screen.findByText('This person changed since you opened the dialog. Close it and try again.')).toBeTruthy();
    expect(writes[0]!.match).toBe('"7"');
  });

  it('opens at the current pin for someone who was off the map', async () => {
    setup({ person: offMap, map: () => Response.json({ people: [onMap], unplaced: [] }) });
    await screen.findByText('38.8029, -9.3817');
    expect(screen.getByRole('dialog', { name: 'Adjust pin' })).toBeTruthy();
    expect(find().value).toBe('');
  });

  it('retries both reads when the map fails', async () => {
    const map = vi.fn()
      .mockReturnValueOnce(Response.json({ message: 'Map unavailable' }, { status: 503 }))
      .mockReturnValueOnce(Response.json({ people: [onMap], unplaced: [] }));
    const { writes } = setup({ map });
    await screen.findByText('Map unavailable');
    await press('Try again');
    await screen.findByText('38.8029, -9.3817');
    await press('Drag the pin');
    await press('Save');
    await vi.waitFor(() => expect(writes[0]?.match).toBe('"8"'));
  });

  it('saves on the revision it opened on, once the pin has moved', async () => {
    const { writes, onSaved } = setup();
    expect(screen.getByRole('status').textContent).toBe('Loading address…');
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull();

    await screen.findByText('38.8029, -9.3817');
    expect(screen.getByText('Ana Example · 1 Example Road, Sintra, Portugal')).toBeTruthy();
    expect(find().value).toBe('');
    expect(button('Save').disabled).toBe(true);
    await press('Drag the pin');
    expect(screen.getByText('38.8000, -9.4000')).toBeTruthy();
    expect(button('Save').disabled).toBe(false);
    await press('Put the pin back');
    expect(button('Save').disabled).toBe(true);

    await press('Drag the pin');
    await press('Save');
    await vi.waitFor(() => expect(onSaved).toHaveBeenCalledWith(1));
    expect(writes).toHaveLength(1);
    expect(writes[0]!.match).toBe('"7"');
    expect(writes[0]!.body.addresses.supersede).toEqual([40]);
    expect(writes[0]!.body.addresses.add[0].geo_uri).toBe('geo:38.800000,-9.400000');
  });

  it('opens without a pin, moves it to a found town and says when there is none', async () => {
    const places: unknown[] = [{ label: 'Sintra, Lisbon, Portugal', latitude: 38.8, longitude: -9.38 }];
    setup({ person: offMap, places });
    expect(await screen.findByText('No location yet')).toBeTruthy();
    expect(screen.getByRole('dialog', { name: 'Set location' })).toBeTruthy();
    expect(find().value).toBe('Sintra, Portugal');
    expect(button('Save').disabled).toBe(true);

    await press('Find');
    expect(await screen.findByText('Sintra, Lisbon, Portugal')).toBeTruthy();
    expect(screen.getByText('place -9.38,38.8')).toBeTruthy();
    expect(button('Save').disabled).toBe(false);
    await press('Drag the pin');
    expect(screen.queryByText('Sintra, Lisbon, Portugal')).toBeNull();

    places.length = 0;
    await press('Find');
    expect(await screen.findByText('Nothing found for that place')).toBeTruthy();
    expect(screen.getByText('38.8000, -9.4000')).toBeTruthy();
  });

  it('keeps the town in free text when only the country is structured', async () => {
    setup({ person: offMap, addresses: [address({ street_address: '', locality: '', free_text: '1 Example Road, Sintra' })] });
    await screen.findByText('No location yet');
    expect(find().value).toBe('Sintra, Portugal');
    expect(screen.getByText('Ana Example · 1 Example Road, Sintra, Portugal')).toBeTruthy();
  });

  it('uses the structured town and waits for Find before saving a moved pin', async () => {
    let finish!: (places: unknown[]) => void;
    setup({
      person: offMap,
      addresses: [address({ street_address: 'Main Street', region: 'Lisbon', country_name: '', country_code: 'PT' })],
      places: new Promise((resolve) => { finish = resolve; }),
    });
    await press('Drag the pin');
    expect(find().value).toBe('Sintra, Lisbon, PT');
    expect(button('Save').disabled).toBe(false);
    await press('Find');
    expect(button('Save').disabled).toBe(true);
    finish([{ label: 'Sintra, Lisbon, Portugal', latitude: 38.8, longitude: -9.38 }]);
    await screen.findByText('38.8000, -9.3800');
    expect(button('Save').disabled).toBe(false);
  });

  it('stops saving after an edit made elsewhere', async () => {
    const { onSaved } = setup({
      addresses: [address({ geo_uri: 'geo:38.8029,-9.3817' })],
      patch: () => Response.json({ error: 'person_revision_conflict', message: 'stale' }, { status: 409 }),
    });
    await press('Drag the pin');
    await press('Save');
    expect(await screen.findByText('This person changed since you opened the dialog. Close it and try again.')).toBeTruthy();
    expect(button('Save').disabled).toBe(true);
    expect(button('Use address again').disabled).toBe(true);
    expect(onSaved).not.toHaveBeenCalled();
  });

  it('keeps the pin and lets another failure be tried again', async () => {
    setup({
      patch: () => Response.json({ error: 'person_enrichment_dispatch_in_progress', message: 'Try again shortly' }, { status: 409 }),
    });
    await press('Drag the pin');
    await press('Save');
    expect(await screen.findByText('Try again shortly')).toBeTruthy();
    expect(button('Save').disabled).toBe(false);
    expect(screen.getByText('38.8000, -9.4000')).toBeTruthy();
  });

  it('removes a saved point at once', async () => {
    const { writes, onSaved } = setup({ addresses: [address({ geo_uri: 'geo:38.8029,-9.3817' })] });
    await press('Use address again');
    await vi.waitFor(() => expect(onSaved).toHaveBeenCalledWith(1));
    expect(writes[0]!.body.addresses.add[0]).not.toHaveProperty('geo_uri');
  });

  it.each([
    ['an address without a point', address(), placed(1, 'Ana Example', -9.38, 38.8)],
    ['a point the map could not read', address({ geo_uri: 'geo:nowhere' }), placed(1, 'Ana Example', -9.38, 38.8)],
  ])('has no saved point to remove on %s', async (_, row, person) => {
    setup({ addresses: [row], person });
    await screen.findByRole('button', { name: 'Find' });
    expect(screen.queryByRole('button', { name: 'Use address again' })).toBeNull();
  });

  it('says when the address has gone, and leaves only Cancel', async () => {
    const { onClose } = setup({ addresses: [] });
    expect(await screen.findByText('This person no longer has an address.')).toBeTruthy();
    expect(button('Save').disabled).toBe(true);
    await press('Cancel');
    expect(onClose).toHaveBeenCalledOnce();
  });

  it('saves a found place without a map', async () => {
    const { writes, onSaved } = setup({ person: offMap, places: [{ label: 'Sintra, Lisbon, Portugal', latitude: 38.8, longitude: -9.38 }] });
    await press('Lose the pin map');
    expect(screen.getByText("This browser can't draw the map, which needs WebGL. You can still set the location with Find a place.")).toBeTruthy();
    await press('Find');
    expect(await screen.findByText('38.8000, -9.3800')).toBeTruthy();
    await press('Save');
    await vi.waitFor(() => expect(onSaved).toHaveBeenCalledWith(1));
    expect(writes[0]!.body.addresses.add[0].geo_uri).toBe('geo:38.800000,-9.380000');
  });
});
