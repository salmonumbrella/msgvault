import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { expect, it } from 'vitest';
import { createAPIClient } from '../../api/client';
import { pathOf, person, requestOf } from '../../directory/entity-fixtures.test-support';
import { personGroup } from '../../people/person-header-fixtures.test-support';
import PersonGroups from './PersonGroups.svelte';

/** A daemon holding groups in the owner's order, and which of them person 7 is in. */
function setup(names: [number, string][], joined: number[], options: { refuse?: string; refuseJoin?: boolean; failLoads?: number; holdCreate?: Promise<void> } = {}) {
  const groups = names.map(([id, name]) => personGroup(id, name));
  const members = new Set(joined);
  const writes: [string, unknown][] = [];
  let failLoads = options.failLoads ?? 0;
  const client = createAPIClient(async input => {
    const request = requestOf(input), path = pathOf(request);
    if (request.method === 'GET') {
      if (failLoads > 0) { failLoads -= 1; return Response.json({ error: 'internal_error' }, { status: 500 }); }
      return Response.json({ groups: path === '/api/v1/people/7/groups' ? groups.filter(({ id }) => members.has(id)) : groups });
    }
    const body = await request.json();
    writes.push([path, body]);
    if (options.refuse) return Response.json({ error: options.refuse, message: 'refused' }, { status: options.refuse === 'internal_error' ? 500 : 404 });
    if (options.refuseJoin && path.endsWith('/members')) return Response.json({ error: 'internal_error', message: 'refused' }, { status: 500 });
    if (path === '/api/v1/person-groups') {
      await options.holdCreate;
      if (groups.some(({ name }) => name.toLowerCase() === body.name.toLowerCase())) return Response.json({ error: 'person_group_name_taken', message: 'taken' }, { status: 409 });
      const created = personGroup(100, body.name);
      groups.push(created);
      return Response.json(created, { status: 201 });
    }
    const id = Number(path.split('/')[4]);
    if (path.endsWith('/remove')) members.delete(id); else members.add(id);
    return Response.json({});
  });
  const view = render(PersonGroups, { client, person: person(7) });
  const open = (id: number) => view.rerender({ client, person: person(id) });
  return { groups, members, writes, open, view };
}

const addButton = () => screen.getByRole('button', { name: '+ group' });
const chip = (name: string) => screen.queryByRole('button', { name: `Remove from ${name}` });
const offered = () => screen.queryAllByRole('option').map(option => option.textContent?.trim());
async function openPicker(typed = ''): Promise<HTMLInputElement> {
  await waitFor(() => expect(addButton().getAttribute('aria-disabled')).toBe('false'));
  await fireEvent.click(addButton());
  const input = screen.getByRole('combobox', { name: 'Find or create a group' }) as HTMLInputElement;
  if (typed) await fireEvent.input(input, { target: { value: typed } });
  return input;
}
const added = (id: number) => [`/api/v1/person-groups/${id}/members`, { person_ids: [7] }];

it("shows the person's groups and removes one, moving focus to the next", async () => {
  const { writes } = setup([[3, 'Investors'], [5, 'Family'], [8, 'Neighbors']], [3, 5]);
  const remove = await screen.findByRole('button', { name: 'Remove from Investors' });
  expect(chip('Neighbors')).toBeNull();
  remove.focus();
  await fireEvent.click(remove);
  await waitFor(() => expect(chip('Investors')).toBeNull());
  expect(writes).toEqual([['/api/v1/person-groups/3/members/remove', { person_ids: [7] }]]);
  await waitFor(() => expect(document.activeElement).toBe(chip('Family')));
});

it("adds a chosen group, offering only groups the person isn't in", async () => {
  // A group may be named like another group's ID.
  const { writes } = setup([[3, 'Investors'], [5, 'Family'], [8, '3']], [3]);
  await openPicker();
  expect(offered()).toEqual(['Family', '3']);
  await fireEvent.click(screen.getByRole('option', { name: '3' }));
  await waitFor(() => expect(chip('3')).not.toBeNull());
  expect(writes).toEqual([added(8)]);
  expect(document.activeElement).toBe(addButton());
});

it('creates the first group with the typed name on Enter and adds the person to it', async () => {
  const { writes } = setup([], []);
  const input = await openPicker('Advisors');
  // A trailing space changes nothing that would be created, and Enter still takes it.
  await fireEvent.input(input, { target: { value: 'Advisors ' } });
  await fireEvent.keyDown(input, { key: 'Enter' });
  await waitFor(() => expect(chip('Advisors')).not.toBeNull());
  expect(writes).toEqual([['/api/v1/person-groups', { name: 'Advisors' }], added(100)]);
});

it.each([
  ['', [] as number[], 'Family'],
  [' the person is in, marked Added,', [5], expect.stringMatching(/^Family\s*Added$/)],
])('takes a name in other capitals as the group%s and puts it first, so that Enter joins no other', async (_, joined, first) => {
  const { writes } = setup([[3, 'Family friends'], [5, 'Family']], joined);
  const input = await openPicker('  fAMILY ');
  expect(offered()).toEqual([first, 'Family friends']);
  // An edit that changes only capitals.
  await fireEvent.input(input, { target: { value: '  FAMILY ' } });
  await fireEvent.keyDown(input, { key: 'Enter' });
  await waitFor(() => expect(writes).toEqual([added(5)]));
  await waitFor(() => expect(chip('Family')).not.toBeNull());
  expect(chip('Family friends')).toBeNull();
});

it.each([
  ['Κόσμος', 'Κόσ', ['Κόσμος', 'Create group "Κόσ"']],
  ['Straße', 'STRAẞE', ['Straße']],
  ['Kır', 'Kir', ['Create group "Kir"']],
  ['Family', '\u0085FAMILY\u0085', ['Family']],
  // Pasted with a byte-order mark, which the picker trims from what it would create.
  ['Team', '\uFEFFTeam', ['Team']],
])('compares %s with the typed %s as the server does', async (name, typed, expected) => {
  setup([[3, name]], []);
  await openPicker(typed);
  expect(offered()).toEqual(expected);
});

it('adds the new group to the person it was created for, after leaving the person', async () => {
  let release!: () => void;
  const { writes, open, view } = setup([], [], { holdCreate: new Promise<void>(resolve => { release = resolve; }) });
  await openPicker('Advisors');
  await fireEvent.click(screen.getByRole('option', { name: 'Create group "Advisors"' }));
  await waitFor(() => expect(writes).toHaveLength(1));
  // The join keeps the ID it started with, and is still sent once these groups are gone.
  await open(9);
  view.unmount();
  release();
  await waitFor(() => expect(writes).toHaveLength(2));
  expect(writes[1]).toEqual(added(100));
});

it('adds the person to a group that was made after the list was read', async () => {
  const { groups, writes } = setup([[3, 'Investors']], []);
  await openPicker('family');
  groups.push(personGroup(5, 'Family'));
  await fireEvent.click(screen.getByRole('option', { name: 'Create group "family"' }));
  await waitFor(() => expect(chip('Family')).not.toBeNull());
  expect(writes).toEqual([['/api/v1/person-groups', { name: 'family' }], added(5)]);
  expect(screen.queryByText('A group with this name exists')).toBeNull();
});

it('says that the groups did not load and reads them again on Retry', async () => {
  setup([[3, 'Investors']], [3], { failLoads: 2 });
  await screen.findByText("Couldn't load groups.");
  await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
  await waitFor(() => expect(chip('Investors')).not.toBeNull());
  expect(screen.queryByText("Couldn't load groups.")).toBeNull();
  expect(document.activeElement).toBe(addButton());
});

it('says why a change was refused and leaves the chips', async () => {
  setup([[3, 'Investors']], [3], { refuse: 'internal_error' });
  const remove = await screen.findByRole('button', { name: 'Remove from Investors' });
  await fireEvent.click(remove);
  await screen.findByText("Couldn't remove from the group.");
  expect(chip('Investors')).not.toBeNull();
});

it('drops a group that was deleted elsewhere, and keeps saying why the change was refused', async () => {
  const { groups, members } = setup([[3, 'Investors'], [5, 'Family']], [3], { refuse: 'person_group_not_found' });
  const remove = await screen.findByRole('button', { name: 'Remove from Investors' });
  groups.splice(0, 1);
  members.delete(3);
  remove.focus();
  await fireEvent.click(remove);
  await waitFor(() => expect(chip('Investors')).toBeNull());
  expect(screen.getByText('This group no longer exists')).toBeDefined();
  await waitFor(() => expect(document.activeElement).toBe(addButton()));
  await openPicker();
  expect(offered()).toEqual(['Family']);
});

it('offers a group made by a change that was then refused as an existing one', async () => {
  setup([], [], { refuseJoin: true });
  await fireEvent.keyDown(await openPicker('Advisors'), { key: 'Enter' });
  await screen.findByText("Couldn't add to the group.");
  await openPicker('Advisors');
  expect(offered()).toEqual(['Advisors']);
});

it("shows every group's chip, however many the person is in", async () => {
  const names = Array.from({ length: 9 }, (_, index): [number, string] => [index + 1, `Group ${index + 1}`]);
  setup(names, names.map(([id]) => id));
  await screen.findByRole('button', { name: 'Remove from Group 9' });
});

it('sends a change once for a double click', async () => {
  const { writes } = setup([[3, 'Investors']], [3]);
  const remove = await screen.findByRole('button', { name: 'Remove from Investors' });
  await fireEvent.click(remove);
  await fireEvent.click(remove);
  await waitFor(() => expect(chip('Investors')).toBeNull());
  expect(writes).toHaveLength(1);
});
