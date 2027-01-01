import { dismissFlash, getFlashes, runFlashAction } from '@kenn-io/kit-ui';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import PeopleGroupsSettings from './PeopleGroupsSettings.svelte';

afterEach(() => dismissFlash());

const when = '2026-12-01T00:00:00Z';

function renderGroups(initial: [string, number[], string?][], { refuse = 0, failList = false } = {}) {
  let groups = initial.map(([name, members, icon = 'users'], index) => ({ id: index + 1, name, icon, members }));
  let nextID = groups.length + 1;
  const writes: { method: string; path: string; body?: unknown }[] = [];
  const row = ({ members, ...group }: (typeof groups)[number], position: number) => ({ ...group, position, member_count: members.length, created_at: when, updated_at: when });
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    if (path === '/api/v1/people/directory') return Response.json({ people: [{ id: 7, display_name: 'Synthetic Person', organizations: [] }] });
    if (request.method === 'GET') {
      if (failList) { failList = false; return Response.json({ message: 'Unavailable' }, { status: 503 }); }
      return Response.json({ groups: groups.map(row) });
    }
    const body = request.method === 'DELETE' ? undefined : await request.json() as { name?: string; icon?: string; group_ids?: number[]; person_ids?: number[] };
    writes.push({ method: request.method, path, body });
    if (refuse) return Response.json({ error: 'refused', message: 'The write was refused' }, { status: refuse });
    const [, , , , id, action, verb] = path.split('/');
    const group = groups.find(other => other.id === Number(id));
    if (id === 'order') {
      groups = body!.group_ids!.map(next => groups.find(other => other.id === next)!);
      return Response.json({ groups: groups.map(row) });
    }
    if (!group) {
      groups.push({ id: nextID++, name: body!.name!, icon: body!.icon!, members: [] });
      return Response.json(row(groups.at(-1)!, groups.length - 1), { status: 201 });
    }
    if (request.method === 'DELETE') {
      groups = groups.filter(other => other !== group);
      return new Response(null, { status: 204 });
    }
    if (action === 'members') {
      const changed = body!.person_ids!.filter(person => group.members.includes(person) === (verb === 'remove'));
      group.members = verb === 'remove' ? group.members.filter(person => !changed.includes(person)) : [...group.members, ...changed];
      return Response.json(verb === 'remove' ? { removed_person_ids: changed } : { added_person_ids: changed });
    }
    Object.assign(group, body);
    return Response.json(row(group, 0));
  });
  const onOpenGroup = vi.fn();
  const onGroupDelete = vi.fn();
  render(PeopleGroupsSettings, { client, onOpenGroup, onGroupDelete });
  return { writes, onOpenGroup, onGroupDelete };
}

const press = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }));
const focused = (name: string) => waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name })));
const flashed = (message: string) => waitFor(() => expect(getFlashes().at(-1)?.message).toBe(message));

async function addPerson(group: string) {
  await press(`Add people to ${group}`);
  await fireEvent.click(await screen.findByRole('option', { name: /Synthetic Person/ }));
}

it('lists each group with its count and asks People for one', async () => {
  const { onOpenGroup } = renderGroups([['Advisors', [1]], ['Investors', [1, 2, 3], 'anchor']]);
  expect(await screen.findByText('1 person')).toBeDefined();
  expect(screen.getByText('3 people')).toBeDefined();
  await press('Show Investors in People');
  expect(onOpenGroup).toHaveBeenCalledWith(2);
});

it('shows the default icon for one it does not know', async () => {
  renderGroups([['Advisors', [], 'users'], ['Investors', [], 'anchor'], ['Family', [], 'house']]);
  const drawn = async (name: string) => (await screen.findByRole('button', { name: `Change icon for ${name}` })).innerHTML;
  expect(await drawn('Investors')).toBe(await drawn('Advisors'));
  expect(await drawn('Family')).not.toBe(await drawn('Advisors'));
});

it('creates a group with the picked icon, last in the list', async () => {
  const { writes } = renderGroups([['Advisors', []]]);
  await press('New group');
  await fireEvent.input(screen.getByRole('textbox', { name: 'Name' }), { target: { value: ' Investors ' } });
  await fireEvent.click(screen.getByRole('radio', { name: 'Gem' }));
  await press('Create');
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
  expect(writes).toEqual([{ method: 'POST', path: '/api/v1/person-groups', body: { name: 'Investors', icon: 'gem' } }]);
  await waitFor(() => expect(within(screen.getAllByRole('listitem').at(-1)!).getByText('Investors')).toBeDefined());
});

it('keeps the typed name when a new group takes a name already used', async () => {
  renderGroups([['Advisors', []]], { refuse: 409 });
  await press('New group');
  const field = screen.getByRole('textbox', { name: 'Name' });
  await fireEvent.input(field, { target: { value: 'advisors' } });
  await fireEvent.keyDown(field, { key: 'Enter' });
  expect(await screen.findByText('A group with this name exists')).toBeDefined();
  expect(screen.getByRole('dialog')).toBeDefined();
  expect(field).toHaveProperty('value', 'advisors');
});

it('changes the icon of a group', async () => {
  const { writes } = renderGroups([['Advisors', []]]);
  await press('Change icon for Advisors');
  expect(screen.getByRole('radio', { name: 'People' }).getAttribute('aria-checked')).toBe('true');
  await fireEvent.click(screen.getByRole('radio', { name: 'Star' }));
  await press('Save');
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
  expect(writes).toEqual([{ method: 'PATCH', path: '/api/v1/person-groups/1', body: { icon: 'star' } }]);
});

it('renames a group', async () => {
  const { writes } = renderGroups([['Advisors', []]]);
  await press('Rename Advisors');
  const field = screen.getByRole('textbox', { name: 'New name for Advisors' });
  await fireEvent.input(field, { target: { value: 'Mentors' } });
  await fireEvent.keyDown(field, { key: 'Enter' });
  await focused('Rename Mentors');
  expect(writes).toEqual([{ method: 'PATCH', path: '/api/v1/person-groups/1', body: { name: 'Mentors' } }]);
});

it('keeps the typed name when a rename takes a name already used', async () => {
  renderGroups([['Advisors', []], ['Investors', []]], { refuse: 409 });
  await press('Rename Advisors');
  const field = screen.getByRole('textbox', { name: 'New name for Advisors' });
  await fireEvent.input(field, { target: { value: 'Investors' } });
  await press('Save');
  expect((await screen.findByRole('alert')).textContent).toBe('A group with this name exists');
  expect(field).toHaveProperty('value', 'Investors');
});

it('saves the whole order after a move and keeps focus on the moved group', async () => {
  const { writes } = renderGroups([['Advisors', []], ['Family', []], ['Investors', []]]);
  expect((await screen.findByRole('button', { name: 'Move Advisors up' })).hasAttribute('disabled')).toBe(true);
  expect(screen.getByRole('button', { name: 'Move Investors down' }).hasAttribute('disabled')).toBe(true);
  const up = screen.getByRole('button', { name: 'Move Family up' });
  up.focus();
  await fireEvent.click(up);
  // Family is now first, so the pressed button is disabled.
  await focused('Move Family down');
  expect(writes).toEqual([{ method: 'PUT', path: '/api/v1/person-groups/order', body: { group_ids: [2, 1, 3] } }]);
});

it('says why a move was refused', async () => {
  renderGroups([['Advisors', []], ['Family', []]], { refuse: 400 });
  await press('Move Family up');
  expect((await screen.findByRole('alert')).textContent).toContain('The write was refused');
});

it('adds a person and takes only them out again on Undo', async () => {
  const { writes } = renderGroups([['Investors', [1]]]);
  await addPerson('Investors');
  await flashed('Added Synthetic Person to Investors');
  expect(await screen.findByText('2 people')).toBeDefined();
  runFlashAction(getFlashes().at(-1)!.id);
  expect(await screen.findByText('1 person')).toBeDefined();
  expect(writes).toEqual([
    { method: 'POST', path: '/api/v1/person-groups/1/members', body: { person_ids: [7] } },
    { method: 'POST', path: '/api/v1/person-groups/1/members/remove', body: { person_ids: [7] } },
  ]);
});

it('says somebody is already in the group, with nothing to undo', async () => {
  renderGroups([['Investors', [7]]]);
  await addPerson('Investors');
  await flashed('Synthetic Person is already in Investors');
  expect(getFlashes().at(-1)?.action).toBeUndefined();
});

it('asks before deleting a group', async () => {
  const { writes, onGroupDelete } = renderGroups([['Investors', [1]]]);
  await press('Delete Investors');
  expect(screen.getByText('People in Investors stay in msgvault.')).toBeDefined();
  expect(writes).toEqual([]);
  await press('Delete group');
  expect(await screen.findByText('No groups yet')).toBeDefined();
  expect(writes).toEqual([{ method: 'DELETE', path: '/api/v1/person-groups/1', body: undefined }]);
  expect(onGroupDelete).toHaveBeenCalledExactlyOnceWith(1);
  await focused('New group');
});

it('says when it is loading, and offers a retry after a failed load', async () => {
  renderGroups([['Investors', []]], { failList: true });
  expect(screen.getByText('Loading groups…')).toBeDefined();
  expect(await screen.findByText("Couldn't load groups.")).toBeDefined();
  expect(screen.queryByText('No groups yet')).toBeNull();
  await press('Retry');
  expect(await screen.findByText('Investors')).toBeDefined();
  expect(screen.queryByText("Couldn't load groups.")).toBeNull();
});
