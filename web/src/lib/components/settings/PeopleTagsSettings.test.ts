import { dismissFlash, getFlashes } from '@kenn-io/kit-ui';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import PeopleTagsSettings from './PeopleTagsSettings.svelte';

afterEach(() => dismissFlash());

function renderTags(initial: [string, number][], { refuse = false, failFirstList = false } = {}) {
  let tags = initial.map(([value, person_count]) => ({ value, person_count }));
  let lists = 0;
  const writes: { path: string; body: unknown }[] = [];
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    if (request.method === 'GET' && path === '/api/v1/people/categories') {
      if (failFirstList && lists++ === 0) return Response.json({ error: 'person_category_failed', message: 'Person tag operation failed' }, { status: 500 });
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
  const onDirectoryChange = vi.fn();
  render(PeopleTagsSettings, { client, onOpenTag, onDirectoryChange });
  return { writes, onOpenTag, onDirectoryChange };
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

it('counts the people with each tag', async () => {
  renderTags([['investor', 1], ['vc', 3]]);
  expect(await screen.findByText('1 person')).toBeDefined();
  expect(screen.getByText('3 people')).toBeDefined();
});

it('asks before a rename that merges two tags and sends the existing spelling', async () => {
  const { writes, onDirectoryChange } = renderTags([['Investor', 2], ['vc', 3]]);
  await typeName('vc', ' investor ');
  expect(await screen.findByText('Merge vc into Investor? This changes 3 people.')).toBeDefined();
  expect(writes).toEqual([]);
  await fireEvent.click(screen.getByRole('button', { name: 'Merge tags' }));
  await flashed('Merged vc into Investor (3 people updated)');
  expect(writes).toEqual([{ path: '/api/v1/people/categories/rename', body: { from: 'vc', to: 'Investor' } }]);
  await waitFor(() => expect(screen.queryByText('vc')).toBeNull());
  expect(onDirectoryChange).toHaveBeenCalledOnce();
  await focused('Rename Investor');
});

it('keeps the typed name when the merge is cancelled', async () => {
  const { writes } = renderTags([['investor', 2], ['vc', 3]]);
  const field = await typeName('vc', 'investor');
  await fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Cancel' }));
  await waitFor(() => expect(field).toHaveProperty('readOnly', false));
  expect(field).toHaveProperty('value', 'investor');
  expect(document.activeElement).toBe(field);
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
  const { writes } = renderTags([['vc', 3]], { refuse: true });
  const field = await typeName('vc', '  ');
  expect((await screen.findByRole('alert')).textContent).toBe('Enter a tag name.');
  expect(writes).toEqual([]);
  await fireEvent.input(field, { target: { value: 'angel' } });
  await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
  await waitFor(() => expect(screen.getByRole('alert').textContent).toBe('Tag was refused'));
  expect(field).toHaveProperty('value', 'angel');
});

it('filters tags and deletes one after confirming', async () => {
  const { writes, onDirectoryChange } = renderTags([['investor', 2], ['mentor', 1]]);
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
  expect(onDirectoryChange).toHaveBeenCalledOnce();
  await waitFor(() => expect(document.activeElement).toBe(filter));
});

it('says why a delete was refused', async () => {
  renderTags([['vc', 3]], { refuse: true });
  await fireEvent.click(await screen.findByRole('button', { name: 'Delete vc' }));
  await fireEvent.click(screen.getByRole('button', { name: 'Delete tag' }));
  expect(await screen.findByText('Tag was refused')).toBeDefined();
  expect(screen.getByRole('dialog')).toBeDefined();
});

it('asks People for the tag', async () => {
  const { onOpenTag } = renderTags([['vc', 3]]);
  await fireEvent.click(await screen.findByRole('button', { name: 'Show vc in People' }));
  expect(onOpenTag).toHaveBeenCalledWith('vc');
});

it('says when it is loading and when there are no tags', async () => {
  renderTags([]);
  expect(screen.getByText('Loading tags…')).toBeDefined();
  expect(await screen.findByText('No tags yet')).toBeDefined();
});

it('retries a failed load', async () => {
  renderTags([['vc', 3]], { failFirstList: true });
  expect(await screen.findByText("Couldn't load tags.")).toBeDefined();
  expect(screen.queryByText('No tags yet')).toBeNull();
  await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
  expect(await screen.findByText('vc')).toBeDefined();
  expect(screen.queryByText("Couldn't load tags.")).toBeNull();
});
