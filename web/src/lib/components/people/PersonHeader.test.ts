import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';
import type { PersonProfilePatchRequest } from '../../api/generated/models';
import { createAPIClient } from '../../api/client';
import { envelope, pathOf, person, postalAddress, requestOf } from '../../directory/entity-fixtures.test-support';
import type { DirectoryReadBundle } from '../../directory/models';
import { DirectoryProfileController } from '../../directory/profile-controller.svelte';
import { emptyProfile } from '../../directory/profile-fixtures.test-support';
import PersonHeader from './PersonHeader.svelte';
import { fakeImageCodec, photo, point } from '../../people/person-header-fixtures.test-support';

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

/** A daemon that applies the header's patches, or answers each write with `failure`. */
function setup(profile: Profile, failure?: { status: number; error: string }) {
  const writes: Request[] = [], reads: string[] = [];
  let revision = 1, nextID = 100;
  const etag = () => ({ headers: { ETag: `"person-7-r${revision}"` } });
  const definition = { id: 2, slug: 'pronouns', universal_id: '5260f45d-7647-4929-9f06-7ebd4d0bd654', is_active: true, options: {} };
  const attributes = { person_id: 7, attributes: [{ definition, current: [{ value: { type: 'text', text: 'they/them' } }], history: [] }] };
  const client = createAPIClient(async input => {
    const request = requestOf(input), path = pathOf(request);
    if (request.method === 'PATCH') {
      writes.push(request.clone());
      if (failure) {
        // The daemon has moved on; a reload reads the newer revision.
        revision = 9;
        return Response.json({ error: failure.error, message: 'stale revision' }, { status: failure.status });
      }
      const patch = await request.json();
      revision += 1;
      if (path.endsWith('/profile')) {
        const { media, contact_points, categories } = patch as PersonProfilePatchRequest;
        const keep = <T extends { envelope: { id: number } }>(rows: T[], gone: number[] = []) => rows.filter(row => !gone.includes(row.envelope.id));
        profile = {
          ...profile,
          media: keep(profile.media, media?.supersede),
          contact_points: [...keep(profile.contact_points, contact_points?.supersede), ...(contact_points?.add ?? []).map(added => link(++nextID, added.uri!))],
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
    if (path === '/api/v1/attribute-definitions') return Response.json({ definitions: [definition] });
    return Response.json({ person_id: 7 });
  });
  const controller = new DirectoryProfileController(client, 7, {
    person: profile.person, structuredProfile: profile, attributes: attributes as unknown as DirectoryReadBundle['attributes'],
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

it('offers one keyboard stop to open details from the avatar and name', async () => {
  const onOpenDetails = vi.fn();
  const view = render(PersonHeader, { client: createAPIClient(), name: 'Example Person', onOpenDetails });
  try {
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

it('writes nothing for a person who is not saved', () => {
  const view = render(PersonHeader, { client: createAPIClient(), name: 'Example Person', onOpenDetails: vi.fn() });
  for (const name of ['Change photo', '+ link', '+ tag']) expect(screen.queryByRole('button', { name })).toBeNull();
  expect(view.container.querySelector('input[type="file"]')).toBeNull();
  view.unmount();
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
  fakeImageCodec(1024, 768);
  const { view, writes, fileInput } = setup(profile);
  await choose(fileInput, png());
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0]!.headers.get('If-Match')).toBe('"person-7-r1"');
  expect(await writes[0]!.json()).toEqual({ media: {
    add: [{ media_kind: 'photo', media_type: 'image/png', data: btoa('512x384'), envelope: { source: 'user', pref: 1, ordinal: 7 } }],
    supersede: [5],
  } });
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
  expect(screen.queryByRole('button', { name: 'Reload' })).toBeNull();
  view.unmount();
});

it('says a photo was not saved when the daemon fails', async () => {
  fakeImageCodec(8, 8);
  const { view, fileInput } = setup(savedProfile(), { status: 500, error: 'internal_error' });
  await choose(fileInput, png());
  expect(await screen.findByText("Couldn't save the photo.")).toBeDefined();
  expect(screen.queryByRole('button', { name: 'Reload' })).toBeNull();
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

it('shows the addresses of two links that would read the same', () => {
  const profile = savedProfile();
  const social = (id: number, url: string) => ({ ...link(id, url), address_kind: 'social' });
  profile.contact_points.push(social(3, 'https://github.com/avery'), social(4, 'https://www.linkedin.com/in/avery'), link(5, 'https://example.com/avery'));
  const { view } = setup(profile);
  for (const name of ['github.com/avery', 'linkedin.com/in/avery', 'example.com']) expect(screen.getByRole('link', { name })).toBeDefined();
  view.unmount();
});

it('names the service and scope when one username has no page to show', () => {
  const profile = savedProfile();
  const username = (id: number, value: string, service_slug: string, scope_value?: string) =>
    ({ ...point('username', value, undefined, id), service_slug, scope_value });
  profile.contact_points.push(username(3, 'avery', 'discord'), username(4, 'avery', 'line'),
    username(5, 'avery', 'slack', 'acme'), username(6, 'robin', 'matrix'));
  const { view } = setup(profile);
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
  expect(await writes[0]!.json()).toEqual({ contact_points: { add: [
    { address_kind: 'url', original_value: 'https://example.com/avery', uri: 'https://example.com/avery', envelope: { source: 'user' } },
  ] } });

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

it('does not call a person changed when the daemon is only busy with them', async () => {
  const { view } = setup(savedProfile(), { status: 409, error: 'person_enrichment_dispatch_in_progress' });
  await fireEvent.click(screen.getByRole('button', { name: '+ tag' }));
  await type('Add tags', 'climbing');
  expect(await screen.findByText("Couldn't save this person.")).toBeDefined();
  expect(screen.queryByText('This person changed since you opened it.')).toBeNull();
  expect(screen.queryByRole('button', { name: 'Reload' })).toBeNull();
  view.unmount();
});

it.each([409, 412])('offers Reload after a %i and keeps the typed tag', async status => {
  const { view, controller } = setup(savedProfile(), { status, error: 'person_revision_conflict' });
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
