import { dismissFlash, getFlashes, runFlashAction } from '@kenn-io/kit-ui';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import { directoryPerson } from '../../directory/entity-data.test-support';
import PeopleGroupsSettings from './PeopleGroupsSettings.svelte';

afterEach(() => dismissFlash());

const when = '2026-12-01T00:00:00Z';

// The codes the routes refuse with; 'network' is a daemon that cannot be reached.
const statuses = { person_group_not_found: 404, person_group_name_taken: 409, invalid_person_group: 400 };
type Refusal = keyof typeof statuses | 'network';

// The first write is refused with `refuse`, and later ones succeed.
function renderGroups(initial: [string, number[], string?][], { refuse = undefined as Refusal | undefined, failList = false, failSearch = false, hold = undefined as Promise<void> | undefined } = {}) {
  let groups = initial.map(([name, members, icon = 'users'], index) => ({ id: index + 1, name, icon, members }));
  let nextID = groups.length + 1;
  const writes: { method: string; path: string; body?: unknown }[] = [];
  const searches: string[] = [];
  const row = ({ members, ...group }: (typeof groups)[number], position: number) => ({ ...group, position, member_count: members.length, created_at: when, updated_at: when });
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const { pathname: path, searchParams } = new URL(request.url);
    if (path === '/api/v1/people/directory') {
      if (failSearch) return Response.json({ error: 'unavailable' }, { status: 503 });
      const q = searchParams.get('q') ?? '';
      searches.push(q);
      const known = [directoryPerson(7, { display_name: 'Synthetic Person' }), directoryPerson(8, { display_name: 'Other Person' })];
      return Response.json({ people: known.filter(person => person.display_name!.toLowerCase().includes(q.toLowerCase())) });
    }
    if (request.method === 'GET') {
      if (failList) { failList = false; return Response.json({ message: 'Unavailable' }, { status: 503 }); }
      return Response.json({ groups: groups.map(row) });
    }
    const body = request.method === 'DELETE' ? undefined : await request.json() as { name?: string; icon?: string; group_ids?: number[]; person_ids?: number[] };
    writes.push({ method: request.method, path, body });
    const [, , , , id, action, verb] = path.split('/');
    if (refuse) {
      const code = refuse;
      refuse = undefined;
      if (code === 'network') throw new TypeError('Failed to fetch');
      // The group was deleted elsewhere.
      if (code === 'person_group_not_found') groups = groups.filter(other => other.id !== Number(id));
      // A group was added elsewhere.
      if (code === 'invalid_person_group') groups.push({ id: nextID++, name: 'Friends', icon: 'users', members: [] });
      return Response.json({ error: code, message: code.replaceAll('_', ' ') }, { status: statuses[code] });
    }
    const group = groups.find(other => other.id === Number(id));
    if (id === 'order') {
      groups = body!.group_ids!.map(next => groups.find(other => other.id === next)!);
      const answer = Response.json({ groups: groups.map(row) });
      await hold;
      return answer;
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
      await hold;
      return Response.json(verb === 'remove' ? { removed_person_ids: changed } : { added_person_ids: changed });
    }
    Object.assign(group, body);
    return Response.json(row(group, 0));
  });
  const onOpenGroup = vi.fn();
  const onGroupDelete = vi.fn();
  const { unmount } = render(PeopleGroupsSettings, { client, onOpenGroup, onGroupDelete });
  return { writes, searches, onOpenGroup, onGroupDelete, unmount };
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

it('shows the default icon for one it does not know, and picks it in the dialog', async () => {
  const { writes } = renderGroups([['Advisors', [], 'users'], ['Investors', [], 'anchor'], ['Family', [], 'house']]);
  const drawn = async (name: string) => (await screen.findByRole('button', { name: `Change icon for ${name}` })).innerHTML;
  expect(await drawn('Investors')).toBe(await drawn('Advisors'));
  expect(await drawn('Family')).not.toBe(await drawn('Advisors'));
  await press('Change icon for Investors');
  expect(screen.getByRole('radio', { name: 'People' }).getAttribute('aria-checked')).toBe('true');
  await press('Save');
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
  await press('Change icon for Advisors');
  // The first save holds the dialog's buttons until the list has reloaded.
  await waitFor(() => expect(screen.getByRole('button', { name: 'Cancel' })).toHaveProperty('disabled', false));
  await fireEvent.click(screen.getByRole('radio', { name: 'Star' }));
  await press('Save');
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
  expect(writes).toEqual([
    { method: 'PATCH', path: '/api/v1/person-groups/2', body: { icon: 'anchor' } },
    { method: 'PATCH', path: '/api/v1/person-groups/1', body: { icon: 'star' } },
  ]);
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

it.each<[string, (field: HTMLElement) => Promise<HTMLElement>]>([
  ['Enter', async field => { await fireEvent.keyDown(field, { key: 'Enter' }); return field; }],
  ['Create', async () => { const create = screen.getByRole('button', { name: 'Create' }); create.focus(); await fireEvent.click(create); return create; }],
])('keeps the typed name and focus when %s sends a name already used', async (_, submit) => {
  renderGroups([['Advisors', []]], { refuse: 'person_group_name_taken' });
  await press('New group');
  const field = screen.getByRole('textbox', { name: 'Name' });
  await fireEvent.input(field, { target: { value: 'advisors' } });
  const pressed = await submit(field);
  // A disabled control would drop focus while the name is being saved.
  expect(pressed).toHaveProperty('disabled', false);
  expect(await screen.findByText('A group with this name exists')).toBeDefined();
  expect(screen.getByRole('dialog')).toBeDefined();
  expect(field).toHaveProperty('value', 'advisors');
  expect(document.activeElement).toBe(pressed);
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

it('keeps a group deleted during a slow move off the page', async () => {
  let answer!: () => void;
  renderGroups([['Advisors', []], ['Family', []], ['Investors', []]], { hold: new Promise<void>(resolve => { answer = resolve; }) });
  await press('Move Family up');
  await press('Delete Investors');
  await press('Delete group');
  await waitFor(() => expect(screen.queryByText('Investors')).toBeNull());
  answer();
  await waitFor(() => expect(screen.getByRole('button', { name: 'Move Family down' }).hasAttribute('disabled')).toBe(false));
  expect(screen.queryByText('Investors')).toBeNull();
});

it('reloads after a move with an out-of-date order, and clears the notice on the next write', async () => {
  const { writes } = renderGroups([['Advisors', []], ['Family', []]], { refuse: 'invalid_person_group' });
  await press('Move Family up');
  expect((await screen.findByRole('alert')).textContent).toContain('The groups changed elsewhere. Try again.');
  expect(await screen.findByText('Friends')).toBeDefined();
  await waitFor(() => expect(screen.getByRole('button', { name: 'Move Family up' }).hasAttribute('disabled')).toBe(false));
  await press('Move Family up');
  await waitFor(() => expect(screen.queryByRole('alert')).toBeNull());
  expect(writes).toHaveLength(2);
});

it.each<[string, () => Promise<unknown>]>([
  ['a rename', async () => {
    await press('Rename Investors');
    await fireEvent.input(screen.getByRole('textbox', { name: 'New name for Investors' }), { target: { value: 'Mentors' } });
    await press('Save');
  }],
  ['an icon change', async () => { await press('Change icon for Investors'); await press('Save'); }],
  ['an addition', () => addPerson('Investors')],
  ['a delete', async () => { await press('Delete Investors'); await press('Delete group'); }],
])('drops a group deleted elsewhere when %s is refused', async (_, act) => {
  renderGroups([['Investors', []]], { refuse: 'person_group_not_found' });
  await act();
  expect(await screen.findByText('This group no longer exists')).toBeDefined();
  expect(await screen.findByText('No groups yet')).toBeDefined();
});

async function renameAdvisors(name: string) {
  await press('Rename Advisors');
  await fireEvent.input(screen.getByRole('textbox', { name: 'New name for Advisors' }), { target: { value: name } });
  await press('Save');
}

it.each<[string, Refusal, () => Promise<unknown>, string, string?]>([
  ['a rename to a name already used', 'person_group_name_taken', () => renameAdvisors('Investors'), 'A group with this name exists', 'Investors'],
  ['a rename that cannot reach the daemon', 'network', () => renameAdvisors('Mentors'), 'Could not rename group.'],
  ['an icon save that cannot reach the daemon', 'network', async () => { await press('Change icon for Advisors'); await press('Save'); }, 'Could not save group.'],
])('says why %s is refused', async (_, refuse, act, message, typed) => {
  renderGroups([['Advisors', []], ['Investors', []]], { refuse });
  await act();
  expect((await screen.findByRole('alert')).textContent).toContain(message);
  if (typed) expect(screen.getByRole('textbox', { name: 'New name for Advisors' })).toHaveProperty('value', typed);
});

it('does not say nobody matches when the person search failed', async () => {
  renderGroups([['Investors', []]], { failSearch: true });
  await press('Add people to Investors');
  expect((await screen.findByRole('alert')).textContent?.trim()).toBe("Couldn't search people.");
  expect(screen.queryByText('No matching people')).toBeNull();
});

it('adds a person and takes only them out again on Undo', async () => {
  const { writes, searches } = renderGroups([['Investors', [1]]]);
  await press('Add people to Investors');
  await screen.findByRole('option', { name: /Other Person/ });
  const field = screen.getByRole('combobox');
  for (const value of ['S', 'Synth']) await fireEvent.input(field, { target: { value } });
  // Old matches go while the next ones are awaited.
  expect(screen.queryByRole('option')).toBeNull();
  const match = await screen.findByRole('option', { name: /Synthetic Person/ });
  expect(screen.queryByRole('option', { name: /Other Person/ })).toBeNull();
  expect(searches).toEqual(['', 'Synth']);
  await fireEvent.click(match);
  await flashed('Added Synthetic Person to Investors');
  expect(await screen.findByText('2 people')).toBeDefined();
  runFlashAction(getFlashes().at(-1)!.id);
  expect(await screen.findByText('1 person')).toBeDefined();
  expect(writes).toEqual([
    { method: 'POST', path: '/api/v1/person-groups/1/members', body: { person_ids: [7] } },
    { method: 'POST', path: '/api/v1/person-groups/1/members/remove', body: { person_ids: [7] } },
  ]);
});

it.each(['before', 'after'])('leaves no Undo message when the add answers %s the section is left', async answered => {
  let answer!: () => void;
  const { writes, unmount } = renderGroups([['Investors', []]], { hold: new Promise<void>(resolve => { answer = resolve; }) });
  await addPerson('Investors');
  await waitFor(() => expect(writes).toHaveLength(1));
  if (answered === 'before') {
    answer();
    await flashed('Added Synthetic Person to Investors');
  }
  unmount();
  answer();
  await new Promise(resolve => setTimeout(resolve, 20));
  expect(getFlashes()).toEqual([]);
});

it('updates the count when somebody was added elsewhere, with nothing to undo', async () => {
  const members: number[] = [];
  renderGroups([['Investors', members]]);
  expect(await screen.findByText('0 people')).toBeDefined();
  members.push(7);
  await addPerson('Investors');
  await flashed('Synthetic Person is already in Investors');
  expect(getFlashes().at(-1)?.action).toBeUndefined();
  expect(await screen.findByText('1 person')).toBeDefined();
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
  await focused('New group');
  expect(await screen.findByText('Investors')).toBeDefined();
  expect(screen.queryByText("Couldn't load groups.")).toBeNull();
});
