import { dismissFlash, getFlashes } from '@kenn-io/kit-ui';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import PeopleTagsSettings from './PeopleTagsSettings.svelte';

afterEach(() => dismissFlash());

function renderTags(initial: [string, number][], { refuse = false, failList = -1, reload = Promise.resolve() } = {}) {
  let tags = initial.map(([value, person_count]) => ({ value, person_count }));
  let lists = 0;
  const writes: { path: string; body: unknown }[] = [];
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    if (request.method === 'GET' && path === '/api/v1/people/categories') {
      if (writes.length) await reload;
      if (lists++ === failList) return Response.json({ error: 'person_category_failed', message: 'Person tag operation failed' }, { status: 500 });
      return Response.json({ categories: tags });
    }
    const body = await request.json() as { from?: string; to?: string; value?: string };
    writes.push({ path, body });
    if (refuse) return Response.json({ error: 'invalid_category', message: 'Tag was refused' }, { status: 400 });
    const removed = tags.find(tag => tag.value === (body.from ?? body.value))!;
    tags = tags.filter(tag => tag !== removed);
    if (body.to && !tags.some(tag => tag.value === body.to)) tags.push({ value: body.to, person_count: removed.person_count });
    return Response.json({ affected_people: removed.person_count });
  });
  const onOpenTag = vi.fn();
  const onTagChange = vi.fn();
  render(PeopleTagsSettings, { client, onOpenTag, onTagChange });
  return { tags, writes, onOpenTag, onTagChange };
}

async function typeName(tag: string, name: string) {
  await fireEvent.click(await screen.findByRole('button', { name: `Rename ${tag}` }));
  const field = screen.getByRole('textbox', { name: `New name for ${tag}` });
  await fireEvent.input(field, { target: { value: name } });
  await fireEvent.keyDown(field, { key: 'Enter' });
  return field;
}

const flashed = (message: string) => waitFor(() => expect(getFlashes()).toMatchObject([{ message }]));
const focused = (name: string) => waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name })));

it('counts the people with each tag and asks People for one', async () => {
  const { onOpenTag } = renderTags([['investor', 1], ['vc', 3]]);
  expect(await screen.findByText('1 person')).toBeDefined();
  expect(screen.getByText('3 people')).toBeDefined();
  await fireEvent.click(screen.getByRole('button', { name: 'Show vc in People' }));
  expect(onOpenTag).toHaveBeenCalledWith('vc');
});

it.each([
  ['Investor', 'investor\u0085'],
  ['istanbul', 'İstanbul'],
  ['ΟΔΟΣ', 'οδοσ'],
])('asks before a rename that merges into %s and sends that spelling', async (existing, typed) => {
  const { writes, onTagChange } = renderTags([[existing, 2], ['vc', 3]]);
  const field = await typeName('vc', typed);
  expect(await screen.findByText(`Merge vc into ${existing}? This changes 3 people.`)).toBeDefined();
  await fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }));
  await waitFor(() => expect(field).toHaveProperty('readOnly', false));
  expect(field).toHaveProperty('value', typed);
  expect(document.activeElement).toBe(field);
  expect(writes).toEqual([]);
  await fireEvent.keyDown(field, { key: 'Enter' });
  await screen.findByRole('dialog');
  await fireEvent.click(screen.getByRole('button', { name: 'Merge tags' }));
  await flashed(`Merged vc into ${existing} (3 people updated)`);
  expect(writes).toEqual([{ path: '/api/v1/people/categories/rename', body: { from: 'vc', to: existing } }]);
  await waitFor(() => expect(screen.queryByText('vc')).toBeNull());
  expect(onTagChange).toHaveBeenCalledExactlyOnceWith('vc', existing);
  await focused(`Rename ${existing}`);
});

it('reads the tags again before a rename, so one added elsewhere is not merged into unasked', async () => {
  const { tags, writes } = renderTags([['vc', 3]], { failList: 1 });
  await screen.findByText('vc');
  tags[0]!.person_count = 4;
  tags.push({ value: 'investor', person_count: 2 });
  const field = await typeName('vc', 'investor');
  expect((await screen.findByRole('alert')).textContent).toBe("Couldn't load tags.");
  expect(field).toHaveProperty('value', 'investor');
  await fireEvent.keyDown(field, { key: 'Enter' });
  expect(await screen.findByText('Merge vc into investor? This changes 4 people.')).toBeDefined();
  expect(writes).toEqual([]);
});

it('renames a tag to new capitals without asking', async () => {
  const { writes } = renderTags([['vc', 3]]);
  await typeName('vc', 'VC');
  await flashed('Renamed vc to VC');
  expect(screen.queryByRole('dialog')).toBeNull();
  expect(writes).toEqual([{ path: '/api/v1/people/categories/rename', body: { from: 'vc', to: 'VC' } }]);
  await focused('Rename VC');
});

it.each([
  ['Escape', (field: HTMLElement) => fireEvent.keyDown(field, { key: 'Escape' })],
  ['Cancel', () => fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))],
])('leaves the tag as it was on %s', async (_, leave) => {
  const { writes } = renderTags([['vc', 3]]);
  await fireEvent.click(await screen.findByRole('button', { name: 'Rename vc' }));
  const field = screen.getByRole('textbox', { name: 'New name for vc' });
  await fireEvent.input(field, { target: { value: 'angel' } });
  await leave(field);
  await focused('Rename vc');
  expect(writes).toEqual([]);
});

it('keeps the typed name when a rename is refused', async () => {
  renderTags([['vc', 3]], { refuse: true });
  await fireEvent.click(await screen.findByRole('button', { name: 'Rename vc' }));
  const field = screen.getByRole('textbox', { name: 'New name for vc' });
  await fireEvent.input(field, { target: { value: 'angel' } });
  await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
  expect((await screen.findByRole('alert')).textContent).toBe('Tag was refused');
  expect(field).toHaveProperty('value', 'angel');
  await fireEvent.input(screen.getByRole('searchbox', { name: 'Filter tags' }), { target: { value: 'mentor' } });
  expect(screen.getByRole('textbox', { name: 'New name for vc' })).toHaveProperty('value', 'angel');
  expect(screen.getByRole('alert').textContent).toBe('Tag was refused');
});

it('holds the other rows until a rename is saved and reloaded', async () => {
  let release!: () => void;
  const { writes } = renderTags([['mentor', 1], ['vc', 3]], { reload: new Promise<void>(resolve => release = resolve) });
  const others = () => ['Rename mentor', 'Delete mentor'].map(name => screen.getByRole('button', { name }).hasAttribute('disabled'));
  await typeName('vc', 'Angel');
  expect(others()).toEqual([true, true]);
  await flashed('Renamed vc to Angel');
  expect(others()).toEqual([true, true]);
  release();
  await focused('Rename Angel');
  expect(others()).toEqual([false, false]);
  expect(writes).toHaveLength(1);
});

it('holds rename until the list has reloaded after a delete', async () => {
  let release!: () => void;
  renderTags([['mentor', 1], ['vc', 3]], { reload: new Promise<void>(resolve => release = resolve) });
  await fireEvent.click(await screen.findByRole('button', { name: 'Delete vc' }));
  await fireEvent.click(screen.getByRole('button', { name: 'Delete tag' }));
  await flashed('Deleted vc');
  const held = () => screen.getByRole('button', { name: 'Rename mentor' }).hasAttribute('disabled');
  expect(held()).toBe(true);
  release();
  await waitFor(() => expect(held()).toBe(false));
});

it('filters tags and deletes one after confirming', async () => {
  const { writes, onTagChange } = renderTags([['investor', 2], ['mentor', 1]]);
  const filter = await screen.findByRole('searchbox', { name: 'Filter tags' });
  await screen.findByText('investor');
  await fireEvent.input(filter, { target: { value: 'MÉN' } });
  expect(screen.queryByText('investor')).toBeNull();
  await fireEvent.click(screen.getByRole('button', { name: 'Delete mentor' }));
  expect(screen.getByText('Remove mentor from 1 person? Their earlier values stay in history.')).toBeDefined();
  expect(writes).toEqual([]);
  await fireEvent.click(screen.getByRole('button', { name: 'Delete tag' }));
  await flashed('Deleted mentor');
  expect(writes).toEqual([{ path: '/api/v1/people/categories/delete', body: { value: 'mentor' } }]);
  expect(await screen.findByText('No tags match')).toBeDefined();
  expect(onTagChange).toHaveBeenCalledExactlyOnceWith('mentor', '');
  await waitFor(() => expect(document.activeElement).toBe(filter));
});

it('says why a delete was refused', async () => {
  renderTags([['vc', 3]], { refuse: true });
  await fireEvent.click(await screen.findByRole('button', { name: 'Delete vc' }));
  await fireEvent.click(screen.getByRole('button', { name: 'Delete tag' }));
  expect(await screen.findByText('Tag was refused')).toBeDefined();
  expect(screen.getByRole('dialog')).toBeDefined();
});

it('says when it is loading and when there are no tags', async () => {
  renderTags([]);
  expect(screen.getByText('Loading tags…')).toBeDefined();
  expect(await screen.findByText('No tags yet')).toBeDefined();
});

it.each([
  ['load', 0],
  ['reload', 1],
])('shows only a retry after a failed %s', async (_, failList) => {
  renderTags([['investor', 2], ['vc', 3]], { failList });
  if (failList) {
    await fireEvent.click(await screen.findByRole('button', { name: 'Delete vc' }));
    await fireEvent.click(screen.getByRole('button', { name: 'Delete tag' }));
  }
  expect(await screen.findByText("Couldn't load tags.")).toBeDefined();
  expect(screen.queryByRole('button', { name: 'Rename investor' })).toBeNull();
  expect(screen.queryByText('No tags yet')).toBeNull();
  await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
  expect(await screen.findByText('investor')).toBeDefined();
  expect(screen.queryByText("Couldn't load tags.")).toBeNull();
});
