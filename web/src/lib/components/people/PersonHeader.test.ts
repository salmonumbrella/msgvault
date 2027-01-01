import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';
import type { PersonProfilePatchRequest } from '../../api/generated/models';
import { createAPIClient } from '../../api/client';
import { envelope, pathOf, person, postalAddress, requestOf } from '../../directory/entity-fixtures.test-support';
import type { DirectoryReadBundle } from '../../directory/models';
import { DirectoryProfileController } from '../../directory/profile-controller.svelte';
import { emptyProfile } from '../../directory/profile-fixtures.test-support';
import PersonHeader from './PersonHeader.svelte';
import { contactFrequency } from '../../people/keep-in-touch';
import { fakeImageCodec, frequencyDefinition, photo, point } from '../../people/person-header-fixtures.test-support';

afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); });

type Profile = NonNullable<DirectoryReadBundle['structuredProfile']>;

function savedProfile(): Profile {
  return emptyProfile({ ...person(7), display_name: 'Avery Example' });
}
function link(id: number, url: string) {
  return point('url', url, url, id);
}
function tag(id: number, value: string) {
  return { person_id: 7, envelope: envelope(id), original_value: value, normalized_value: value.toLowerCase() };
}

/** A daemon that applies the header's writes, or answers each one with `failure`. A renamed field keeps its ID. */
function setup(profile: Profile, failure?: { status: number; error: string }, days?: number) {
  const writes: Request[] = [], reads: string[] = [];
  let revision = 1, nextID = 100;
  const etag = () => ({ headers: { ETag: `"person-7-r${revision}"` } });
  const definition = { id: 2, slug: 'pronouns', universal_id: '5260f45d-7647-4929-9f06-7ebd4d0bd654', is_active: true, options: {} };
  const frequency = frequencyDefinition('frequency_2');
  const interval = (value: number) => ({ id: ++nextID, definition_id: 3, value: { type: 'integer', integer: value } });
  const attributes = { person_id: 7, attributes: [
    { definition, current: [{ value: { type: 'text', text: 'they/them' } }], history: [] },
    { definition: frequency, current: days ? [interval(days)] : [], history: [] },
  ] };
  const client = createAPIClient(async input => {
    const request = requestOf(input), path = pathOf(request);
    if (request.method !== 'GET') {
      writes.push(request.clone());
      if (failure) {
        // The daemon has moved on; a reload reads the newer revision.
        revision = 9;
        return Response.json({ error: failure.error, message: 'stale revision' }, { status: failure.status });
      }
      if (request.method !== 'PATCH') {
        const group = attributes.attributes[1]!, superseded = group.current[0];
        group.current = request.method === 'PUT' ? [interval((await request.json()).value.integer)] : [];
        return Response.json({ value: group.current[0], superseded });
      }
      const patch = await request.json();
      revision += 1;
      if (path.endsWith('/profile')) {
        const { media, contact_points, categories, dates } = patch as PersonProfilePatchRequest;
        const keep = <T extends { envelope: { id: number } }>(rows: T[], gone: number[] = []) => rows.filter(row => !gone.includes(row.envelope.id));
        profile = {
          ...profile,
          media: keep(profile.media, media?.supersede),
          contact_points: [...keep(profile.contact_points, contact_points?.supersede), ...(contact_points?.add ?? []).map(added => link(++nextID, added.uri!))],
          dates: keep(profile.dates, dates?.supersede),
          categories: [...keep(profile.categories, categories?.supersede), ...(categories?.add ?? []).map(added => tag(++nextID, added.original_value))],
        };
        return Response.json(profile, etag());
      }
      profile = { ...profile, person: { ...profile.person, display_name: patch.display_name } };
      return Response.json(profile.person, etag());
    }
    reads.push(path);
    if (path === '/api/v1/communication-services') return Response.json({ services: [{ slug: 'telegram', is_active: true, profile_url_template: 'https://t.me/{username}' }] });
    if (path === '/api/v1/people/7') return Response.json(profile.person, etag());
    if (path === '/api/v1/people/7/profile') return Response.json(profile, etag());
    if (path === '/api/v1/people/7/attributes') return Response.json(attributes);
    if (path === '/api/v1/attribute-definitions') return Response.json({ definitions: [definition, frequency] });
    return Response.json({ person_id: 7 });
  });
  const controller = new DirectoryProfileController(client, 7, {
    person: profile.person, structuredProfile: profile, attributes: structuredClone(attributes) as unknown as DirectoryReadBundle['attributes'],
    etags: { person: '"person-7-r1"', structuredProfile: '"person-7-r1"' }, errors: {},
  });
  const onAnnounce = vi.fn(), onOpenDetails = vi.fn();
  const view = render(PersonHeader, { client, name: 'Avery Example', email: 'avery@example.com', profile: controller, role: 'Engineer at Example Labs', onOpenDetails, onAnnounce });
  const fileInput = view.container.querySelector<HTMLInputElement>('input[type="file"]')!;
  return { view, controller, writes, reads, onAnnounce, onOpenDetails, fileInput };
}

const choose = (input: HTMLInputElement, file: File) => fireEvent.change(input, { target: { files: [file] } });
const png = () => new File([new Uint8Array([1, 2, 3])], 'avery.png', { type: 'image/png' });
async function type(label: string, value: string, key = 'Enter'): Promise<HTMLInputElement> {
  const input = screen.getByRole('textbox', { name: label }) as HTMLInputElement;
  await fireEvent.input(input, { target: { value } });
  await fireEvent.keyDown(input, { key });
  return input;
}

it('offers one keyboard stop for details and no edits for an unsaved person', async () => {
  const onOpenDetails = vi.fn();
  const view = render(PersonHeader, { client: createAPIClient(), name: 'Example Person', onOpenDetails });
  try {
    for (const name of ['Change photo', '+ link', '+ tag', 'Keep in touch']) expect(screen.queryByRole('button', { name })).toBeNull();
    expect(view.container.querySelector('input[type="file"]')).toBeNull();
    expect(screen.getAllByRole('button').filter(button => button.tabIndex >= 0)).toHaveLength(1);
    await fireEvent.click(screen.getByRole('button', { name: 'Example Person' }));
    expect(onOpenDetails).toHaveBeenCalledOnce();
    await fireEvent.click(screen.getByRole('button', { name: 'Open details' }));
    expect(onOpenDetails).toHaveBeenCalledTimes(2);
  } finally { view.unmount(); }
});

it('shows the email once when it is also the person heading', async () => {
  const onOpenDetails = vi.fn();
  const view = render(PersonHeader, { props: { client: createAPIClient(), name: 'alice@example.com', email: 'alice@example.com', onOpenDetails } });
  expect(screen.getAllByText('alice@example.com')).toHaveLength(1);
  await fireEvent.click(screen.getByRole('button', { name: 'alice@example.com' }));
  expect(onOpenDetails).toHaveBeenCalledOnce();

  await view.rerender({ name: 'Alice Example' });
  expect(screen.getByRole('heading', { name: 'Alice Example' })).toBeDefined();
  expect(screen.getByText('alice@example.com')).toBeDefined();

  await view.rerender({ email: '' });
  expect(screen.getByRole('heading', { name: 'Alice Example' })).toBeDefined();
  expect(screen.queryByText('alice@example.com')).toBeNull();
});

it('shows a saved person with pronouns, job, place, local time, links and the stored photo', () => {
  const profile = savedProfile();
  profile.media.push(photo(5));
  profile.addresses.push(postalAddress('1 Example Street', { locality: 'New York', timezone: 'America/New_York' }));
  profile.contact_points.push(link(3, 'https://example.com/avery'));
  profile.categories.push(tag(4, 'Mentor'));
  const { view } = setup(profile);
  expect(screen.getByRole('heading', { level: 2, name: 'Avery Example' })).toBeDefined();
  for (const text of ['they/them', 'Engineer at Example Labs', 'avery@example.com', 'New York', 'Mentor']) expect(screen.getByText(text)).toBeDefined();
  expect(view.container.querySelector('time')!.textContent).toMatch(/\d:\d\d/);
  const anchor = screen.getByRole('link', { name: 'example.com' });
  expect(anchor.getAttribute('href')).toBe('https://example.com/avery');
  expect(anchor.getAttribute('rel')).toBe('noopener noreferrer');
  expect(view.container.querySelector('img')!.getAttribute('src')).toBe('/api/v1/people/7/profile/media/5/content');
});

it('saves a chosen photo over just the shown preferred photo with the current ETag', async () => {
  const profile = savedProfile();
  profile.media.push(photo(5), photo(6));
  fakeImageCodec(8, 8);
  const { view, writes, fileInput } = setup(profile);
  await choose(fileInput, png());
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0]!.headers.get('If-Match')).toBe('"person-7-r1"');
  expect(await writes[0]!.json()).toMatchObject({ media: { add: [{ media_kind: 'photo' }], supersede: [5] } });
  view.unmount();
});

it('sends nothing for a file it cannot save', async () => {
  const { view, controller, writes, fileInput } = setup(savedProfile());
  await choose(fileInput, new File(['x'], 'a.svg', { type: 'image/svg+xml' }));
  expect(await screen.findByText('Choose a JPEG, PNG, WebP or GIF image.')).toBeDefined();
  expect(writes).toHaveLength(0);
  expect([controller.canWriteProfile, controller.draft]).toEqual([true, null]);
  view.unmount();
});

it('holds other edits while a chosen photo is prepared', async () => {
  const profile = savedProfile();
  profile.categories.push(tag(4, 'Mentor'));
  const { decode } = fakeImageCodec(8, 8);
  let finish!: () => void;
  decode.mockImplementationOnce(() => new Promise(resolve => { finish = () => resolve({ width: 8, height: 8, close: () => undefined }); }));
  const { view, controller, writes, fileInput } = setup(profile);
  const picker = vi.spyOn(fileInput, 'click');
  await choose(fileInput, png());
  await fireEvent.click(screen.getByRole('button', { name: 'Remove tag Mentor' }));
  await fireEvent.click(screen.getByRole('button', { name: 'Change photo' }));
  expect(writes).toHaveLength(0);
  expect(picker).not.toHaveBeenCalled();
  finish();
  await waitFor(() => expect(writes).toHaveLength(1));
  expect((await writes[0]!.json()).media.add).toHaveLength(1);
  await waitFor(() => expect(controller.canWriteProfile).toBe(true));
  view.unmount();
});

it.each(['social', 'username'])('links a known %s handle, refuses the same link, and leaves an unknown one as text', async kind => {
  const profile = savedProfile();
  const username = (id: number, value: string, service_slug?: string) => ({ ...point(kind, value, undefined, id), service_slug });
  profile.contact_points.push(username(3, '@avery', 'telegram'), username(4, 'avery_forum'));
  const { view, writes, reads } = setup(profile);
  expect((await screen.findByRole('link', { name: '@avery' })).getAttribute('href')).toBe('https://t.me/avery');
  expect(screen.getByText('avery_forum')).toBeDefined();
  expect(screen.queryByRole('link', { name: 'avery_forum' })).toBeNull();
  await fireEvent.click(screen.getByRole('button', { name: '+ link' }));
  await type('Paste a link', 't.me/avery');
  expect(await screen.findByText('This person already has that link.')).toBeDefined();
  expect(writes).toHaveLength(0);
  expect(reads.filter(path => path === '/api/v1/communication-services')).toHaveLength(1);
  view.unmount();
});

it('distinguishes repeated link labels by address or by service and scope', () => {
  const profile = savedProfile();
  const social = (id: number, url: string) => ({ ...link(id, url), address_kind: 'social' });
  profile.contact_points.push(social(3, 'https://github.com/avery'), social(4, 'https://www.linkedin.com/in/avery'), link(5, 'https://example.com/avery'));
  const username = (id: number, value: string, service_slug: string, scope_value?: string) =>
    ({ ...point('username', value, undefined, id), service_slug, scope_value });
  profile.contact_points.push(username(6, 'avery', 'discord'), username(7, 'avery', 'line'),
    username(8, 'avery', 'slack', 'acme'), username(9, 'robin', 'matrix'));
  const { view } = setup(profile);
  for (const name of ['github.com/avery', 'linkedin.com/in/avery', 'example.com']) expect(screen.getByRole('link', { name })).toBeDefined();
  for (const name of ['discord avery', 'line avery', 'slack acme avery']) {
    expect(screen.getByText(name)).toBeDefined();
    expect(screen.getByRole('button', { name: `Link options for ${name}` })).toBeDefined();
  }
  // A name that is already unique keeps its saved text; only the menu names the service.
  expect(screen.getByText('robin')).toBeDefined();
  expect(screen.getByRole('button', { name: 'Link options for matrix robin' })).toBeDefined();
  view.unmount();
});

it('does not read the service list without a saved username', () => {
  const profile = savedProfile();
  profile.contact_points.push(link(3, 'https://example.com/avery'));
  const { view, reads } = setup(profile);
  expect(reads).toEqual([]);
  view.unmount();
});

it('renames by Enter and restores the heading on Escape', async () => {
  const { view, writes, onOpenDetails } = setup(savedProfile());
  await fireEvent.click(screen.getByRole('button', { name: 'Avery Example' }));
  await type('Name', 'Someone Else', 'Escape');
  expect(await screen.findByRole('heading', { name: 'Avery Example' })).toBeDefined();
  expect(writes).toHaveLength(0);
  await fireEvent.click(screen.getByRole('button', { name: 'Avery Example' }));
  await type('Name', 'Avery Q. Example');
  await waitFor(() => expect(screen.queryByRole('textbox', { name: 'Name' })).toBeNull());
  expect(await writes[0]!.json()).toEqual({ display_name: 'Avery Q. Example' });
  expect(onOpenDetails).not.toHaveBeenCalled();
  view.unmount();
});

it('adds a link once and removes it', async () => {
  const { view, writes } = setup(savedProfile());
  await fireEvent.click(screen.getByRole('button', { name: '+ link' }));
  await type('Paste a link', 'not a link');
  expect(await screen.findByText('Enter a web address, such as example.com/avery.')).toBeDefined();
  await type('Paste a link', 'example.com/avery');
  await screen.findByRole('link', { name: 'example.com' });
  expect((await writes[0]!.json()).contact_points.add[0].uri).toBe('https://example.com/avery');

  await fireEvent.click(await screen.findByRole('button', { name: '+ link' }));
  await type('Paste a link', 'http://www.example.com/avery/');
  expect(await screen.findByText('This person already has that link.')).toBeDefined();
  expect(writes).toHaveLength(1);

  await fireEvent.click(screen.getByRole('button', { name: 'Link options for example.com/avery' }));
  await fireEvent.click(screen.getByRole('menuitem', { name: 'Remove link' }));
  await waitFor(() => expect(screen.queryByRole('link', { name: 'example.com' })).toBeNull());
  expect(await writes[1]!.json()).toEqual({ contact_points: { supersede: [101] } });
  view.unmount();
});

it('saves two tags in one change and leaves an empty field focused', async () => {
  const profile = savedProfile();
  profile.categories.push(tag(4, 'Mentor'));
  const { view, writes } = setup(profile);
  await fireEvent.click(screen.getByRole('button', { name: '+ tag' }));
  await type('Add tags', 'climbing, MENTOR, music');
  await screen.findByRole('button', { name: 'Remove tag music' });
  const empty = async () => waitFor(() => {
    const input = screen.getByRole('textbox', { name: 'Add tags' }) as HTMLInputElement;
    expect(input.value).toBe('');
    expect(document.activeElement).toBe(input);
  });
  await empty();
  expect(writes).toHaveLength(1);
  expect(await writes[0]!.json()).toEqual({ categories: { add: [
    { original_value: 'climbing', envelope: { source: 'user' } }, { original_value: 'music', envelope: { source: 'user' } },
  ] } });
  await type('Add tags', 'Mentor');
  await empty();
  expect(writes).toHaveLength(1);
  await type('Add tags', '');
  await waitFor(() => expect(screen.queryByRole('textbox', { name: 'Add tags' })).toBeNull());
  view.unmount();
});

it('moves focus to the next tag, then the previous, then + tag after a removal', async () => {
  const profile = savedProfile();
  profile.categories.push(tag(4, 'one'), tag(5, 'two'), tag(6, 'three'));
  const { view } = setup(profile);
  for (const [removed, next] of [['two', 'Remove tag three'], ['three', 'Remove tag one'], ['one', '+ tag']] as const) {
    const button = screen.getByRole('button', { name: `Remove tag ${removed}` });
    button.focus();
    await fireEvent.click(button);
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: next })));
  }
  view.unmount();
});

it.each([
  { status: 500, error: 'internal_error', message: "Couldn't save the photo." },
  { status: 409, error: 'person_enrichment_dispatch_in_progress', message: "Couldn't save this person." },
])('reports $error without asking to reload', async ({ status, error, message }) => {
  const { view, fileInput } = setup(savedProfile(), { status, error });
  if (status === 500) {
    fakeImageCodec(8, 8);
    await choose(fileInput, png());
  } else {
    await fireEvent.click(screen.getByRole('button', { name: '+ tag' }));
    await type('Add tags', 'climbing');
  }
  expect(await screen.findByText(message)).toBeDefined();
  expect(screen.queryByText('This person changed since you opened it.')).toBeNull();
  expect(screen.queryByRole('button', { name: 'Reload' })).toBeNull();
  view.unmount();
});

it('offers Reload after a revision conflict and keeps the typed tag', async () => {
  const { view, controller } = setup(savedProfile(), { status: 409, error: 'person_revision_conflict' });
  await fireEvent.click(screen.getByRole('button', { name: '+ tag' }));
  const input = await type('Add tags', 'climbing');
  expect(await screen.findByText('This person changed since you opened it.')).toBeDefined();
  expect(input.value).toBe('climbing');
  await waitFor(() => expect(input.disabled).toBe(true));
  await fireEvent.click(screen.getByRole('button', { name: 'Reload' }));
  await waitFor(() => expect(screen.queryByText('This person changed since you opened it.')).toBeNull());
  expect(controller.canWriteProfile).toBe(true);
  expect((screen.getByRole('textbox', { name: 'Add tags' }) as HTMLInputElement).value).toBe('climbing');
  view.unmount();
});

async function openMenu(trigger: string | RegExp): Promise<void> {
  await fireEvent.click(screen.getByRole('button', { name: trigger }));
}

it('saves a custom number of days under the field\u2019s own name', async () => {
  const { view, writes } = setup(savedProfile());
  await openMenu('Keep in touch');
  expect(screen.queryByRole('menuitem', { name: 'Stop' })).toBeNull();
  await fireEvent.click(screen.getByRole('menuitem', { name: 'Custom…' }));
  const days = screen.getByRole('spinbutton', { name: 'Days between contacts (1 to 3660)' });
  const save = screen.getByRole('button', { name: 'Save' });
  expect(days.getAttribute('inputmode')).toBe('numeric');
  for (const value of ['4000', '0']) {
    await fireEvent.focus(days);
    await fireEvent.input(days, { target: { value } });
    expect(save).toHaveProperty('disabled', true);
    await fireEvent.blur(days);
    expect(days).toHaveProperty('value', value);
    expect(days.getAttribute('aria-invalid')).toBe('true');
    expect(save).toHaveProperty('disabled', true);
  }
  await fireEvent.input(days, { target: { value: '45' } });
  await fireEvent.keyDown(days, { key: 'Enter', isComposing: true });
  expect(writes).toHaveLength(0);
  expect(screen.getByRole('spinbutton')).toBe(days);
  await fireEvent.keyDown(days, { key: 'Enter' });
  expect(await screen.findByRole('button', { name: /^Every 45 days/ })).toBeDefined();
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
  expect(new URL(writes[0]!.url).pathname).toBe('/api/v1/people/7/attributes/frequency_2');
  expect(await writes[0]!.json()).toEqual({ value: { type: 'integer', integer: 45 }, expected_value_id: 0, source: 'user' });
  view.unmount();
});

async function enterCustomDays(value: string): Promise<HTMLInputElement> {
  await openMenu('Keep in touch');
  await fireEvent.click(screen.getByRole('menuitem', { name: 'Custom…' }));
  const days = screen.getByRole('spinbutton') as HTMLInputElement;
  await fireEvent.input(days, { target: { value } });
  await fireEvent.keyDown(days, { key: 'Enter' });
  return days;
}

it('keeps the Custom dialog and its number open when the save fails', async () => {
  const { view, writes } = setup(savedProfile(), { status: 500, error: 'internal_error' });
  const days = await enterCustomDays('49');
  // A second Enter while the write is in flight adds nothing.
  await fireEvent.keyDown(days, { key: 'Enter' });
  const dialog = screen.getByRole('dialog', { name: 'Keep in touch' });
  expect(await within(dialog).findByText("Couldn't save this person.")).toBeDefined();
  expect(days.value).toBe('49');
  expect(writes).toHaveLength(1);
  expect(screen.getAllByText("Couldn't save this person.")).toHaveLength(1);
  expect(within(dialog).queryByRole('button', { name: 'Reload' })).toBeNull();
  await fireEvent.keyDown(days, { key: 'Enter' });
  await waitFor(() => expect(writes).toHaveLength(2));
  await waitFor(() => expect(within(dialog).getByRole('button', { name: 'Cancel' })).toHaveProperty('disabled', false));
  await fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
  expect(screen.queryByRole('dialog')).toBeNull();
  // With the dialog gone, the header says it.
  expect(screen.getAllByText("Couldn't save this person.")).toHaveLength(1);
  view.unmount();
});

it('offers Reload in the Custom dialog when the interval changed elsewhere', async () => {
  const { view } = setup(savedProfile(), { status: 409, error: 'attribute_value_conflict' });
  const days = await enterCustomDays('49');
  const dialog = screen.getByRole('dialog', { name: 'Keep in touch' });
  await fireEvent.click(await within(dialog).findByRole('button', { name: 'Reload' }));
  await waitFor(() => expect(screen.queryByText('This person changed since you opened it.')).toBeNull());
  expect(days.value).toBe('49');
  expect(within(dialog).getByRole('button', { name: 'Save' })).toHaveProperty('disabled', false);
  view.unmount();
});

it('writes nothing for the checked list and still allows Stop after deactivation', async () => {
  const { view, writes, controller } = setup(savedProfile(), undefined, 60);
  await openMenu(/^List B/);
  const checked = screen.getByRole('menuitemradio', { name: 'Every 2 months' });
  expect(checked.getAttribute('aria-checked')).toBe('true');
  await fireEvent.click(checked);
  expect(writes).toHaveLength(0);

  contactFrequency(controller.attributes)!.definition.is_active = false;
  await view.rerender({ contactState: {
    person_id: 7, computed_at: '', interaction_count: 1, stale: false, cadence_status: 'overdue',
    last_contact_at: '2020-01-01T12:00:00Z', cadence_due_at: '2020-03-01T12:00:00Z',
  } });
  expect(screen.getByRole('note').textContent).toMatch(/Reach out: \d+ days overdue/);
  await openMenu(/^List B/);
  const lists = screen.getAllByRole('menuitemradio');
  expect(lists).toHaveLength(4);
  for (const list of lists) expect(list.getAttribute('aria-disabled')).toBe('true');
  const stop = screen.getByRole('menuitem', { name: 'Stop' });
  expect(stop.getAttribute('aria-disabled')).toBeNull();
  await fireEvent.click(stop);
  expect(await screen.findByRole('button', { name: 'Keep in touch' })).toBeDefined();
  expect([writes[0]!.method, new URL(writes[0]!.url).searchParams.get('expected_value_id')]).toEqual(['DELETE', '101']);
  view.unmount();
});

it('offers Reload when the interval changed elsewhere', async () => {
  const { view } = setup(savedProfile(), { status: 409, error: 'attribute_value_conflict' });
  await openMenu('Keep in touch');
  await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Every 3 weeks' }));
  await fireEvent.click(await screen.findByRole('button', { name: 'Reload' }));
  await waitFor(() => expect(screen.queryByText('This person changed since you opened it.')).toBeNull());
  view.unmount();
});

it('shows a date of death and no reminder for a contact state without a due date', async () => {
  const profile = savedProfile();
  profile.dates.push({ person_id: 7, date_kind: 'death', date: { year: 2020 }, original_value: '2020', envelope: envelope(8, { source: 'user' }) });
  const { view } = setup(profile, undefined, 45);
  await view.rerender({ contactState: { person_id: 7, computed_at: '', interaction_count: 1, stale: false, cadence_status: 'unknown', last_contact_at: '2020-01-01T12:00:00Z' } });
  expect(screen.getByText('Died 2020')).toBeDefined();
  expect(screen.queryByRole('note')).toBeNull();
  expect(view.container.querySelector('.kit-avatar__ring-arc')).toBeNull();
  view.unmount();
});
