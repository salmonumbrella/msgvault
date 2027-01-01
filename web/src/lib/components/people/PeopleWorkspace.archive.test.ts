import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { expect, it, onTestFinished, vi } from 'vitest';
import { createAPIClient } from '../../api/client';
import { DirectoryController } from '../../directory/controller.svelte';
import { directoryPerson, pathOf, person, requestOf } from '../../directory/entity-fixtures.test-support';
import { emptyProfile } from '../../directory/profile-fixtures.test-support';
import { DirectoryReviewController } from '../../directory/review-controller.svelte';
import { ExploreState } from '../../explore/state.svelte';
import { meetingFixtureResponse } from '../../meetings/fixtures.test-support';
import { personGroup } from '../../people/person-header-fixtures.test-support';
import { RelationshipsController } from '../../relationships/controller.svelte';
import PeopleWorkspace from './PeopleWorkspace.svelte';

const when = '2026-07-19T10:00:00Z';
const names: Record<number, string> = { 7: 'Synthetic One', 9: 'Synthetic Two' };

/** A daemon with two saved people, whose Directory leaves out the archived ones. */
function daemon() {
  const state = { archived: new Set<number>(), joined: new Set<number>(), failArchiveReads: 0, refuse: false, writes: [] as [string, unknown][], reads: [] as string[], held: undefined as Promise<void> | undefined };
  const client = createAPIClient(async input => {
    const request = requestOf(input), path = pathOf(request);
    const id = Number(path.match(/\/people\/(\d+)/)?.[1]);
    state.reads.push(path);
    if (path === '/api/v1/people/directory') return Response.json({ people: Object.keys(names).map(Number).filter(each => !state.archived.has(each)).map(each => directoryPerson(each, { display_name: names[each] })) });
    if (path.endsWith('/archive')) {
      if (request.method === 'PUT') {
        const { archived } = await request.json();
        state.writes.push([path, { archived }]);
        await state.held;
        if (state.refuse) return Response.json({ error: 'person_profile_not_found', message: 'Person profile not found' }, { status: 404 });
        if (archived) state.archived.add(id); else state.archived.delete(id);
      } else if (state.failArchiveReads > 0) {
        state.failArchiveReads -= 1;
        return Response.json({ error: 'internal_error' }, { status: 500 });
      }
      return Response.json({ person_id: id, archived: state.archived.has(id), archived_at: state.archived.has(id) ? when : null });
    }
    const group = personGroup(3, 'Investors');
    if (path === '/api/v1/person-groups/3/members') {
      const { person_ids } = await request.json();
      await state.held;
      if (state.refuse) return Response.json({ error: 'internal_error', message: 'refused' }, { status: 500 });
      for (const each of person_ids) state.joined.add(each);
      return Response.json({});
    }
    if (path === '/api/v1/person-groups') return Response.json({ groups: [group] });
    if (path.endsWith('/groups')) return Response.json({ groups: state.joined.has(id) ? [group] : [] });
    const saved = { ...person(id), display_name: names[id] };
    const headers = { ETag: `"person-${id}-r1"` };
    if (path === `/api/v1/people/${id}`) return Response.json(saved, { headers });
    if (path === `/api/v1/people/${id}/profile`) return Response.json(emptyProfile(saved), { headers });
    if (path === `/api/v1/people/${id}/attributes`) return Response.json({ person_id: id, attributes: [] });
    if (path === '/api/v1/participants/11') return Response.json({ id: 11, display_label: 'Synthetic Candidate', identifiers: [], activity_count: 1, file_count: 0, source_counts: [], first_at: when, last_at: when });
    return meetingFixtureResponse(path) ?? Response.json({ rows: [] });
  });
  return { state, client };
}

async function open(server = daemon(), target: string | null = null) {
  const { client, state } = server;
  const controller = new RelationshipsController(client, () => 'UTC'), directory = new DirectoryController(client), explore = new ExploreState(null);
  explore.commitNavigation({ workspace: 'relationships', relationshipSaved: true, directoryPersonID: target ? null : 7, relationshipTarget: target });
  if (target) await controller.openTarget(target, {});
  const props = { client, controller, directory, reviews: new DirectoryReviewController(client), onDuplicatesChanged: vi.fn(), urlState: explore.current, target, filesOpen: false, predicate: {}, onNavigate: vi.fn(), onReplaceNavigation: vi.fn(), onDraftNavigation: vi.fn(), onShowAllChange: vi.fn(), onFilesToggle: vi.fn(), onFiltersChange: vi.fn() };
  const view = render(PeopleWorkspace, { props });
  onTestFinished(() => { controller.destroy(); directory.destroy(); explore.destroy(); });
  async function select(id: number): Promise<void> {
    explore.commitNavigation({ directoryPersonID: id });
    await view.rerender({ urlState: explore.current });
    await screen.findByRole('heading', { name: names[id] });
  }
  return { state, directory, select };
}

const listed = () => within(screen.getByRole('grid', { name: 'People results' })).queryByText('Synthetic One');
const badge = () => screen.queryByText('Archived');
async function openMenu(): Promise<string[]> {
  await fireEvent.click(await screen.findByRole('button', { name: 'More actions' }));
  return screen.getAllByRole('menuitem').map(item => item.textContent!.trim());
}
async function choose(action: string): Promise<void> {
  await waitFor(async () => {
    if (!screen.queryByRole('menu')) await openMenu();
    screen.getByRole('menuitem', { name: action });
  });
  await fireEvent.click(screen.getByRole('menuitem', { name: action }));
}

it('archives the open person, leaves them out of the saved list, and brings them back', async () => {
  const { state } = await open();
  await waitFor(() => expect(listed()).not.toBeNull());
  await fireEvent.click(screen.getByRole('checkbox', { name: 'Select Synthetic One' }));
  expect(screen.getByText('1 selected')).toBeDefined();
  await openMenu();
  await screen.findByRole('menuitem', { name: 'Archive' });
  const items = screen.getAllByRole('menuitem').map(item => item.textContent!.trim());
  expect(items.indexOf('Archive')).toBe(items.indexOf('Delete…') - 1);
  await fireEvent.click(screen.getByRole('menuitem', { name: 'Archive' }));
  await waitFor(() => expect(badge()).not.toBeNull());
  await waitFor(() => expect(listed()).toBeNull());
  expect(screen.queryByText('1 selected')).toBeNull();
  expect(screen.getByRole('heading', { name: 'Synthetic One' })).toBeDefined();
  await choose('Unarchive');
  await waitFor(() => expect(badge()).toBeNull());
  await waitFor(() => expect(listed()).not.toBeNull());
  expect(state.writes).toEqual([['/api/v1/people/7/archive', { archived: true }], ['/api/v1/people/7/archive', { archived: false }]]);
});

it("never shows the last person's groups or archive state on the next one", async () => {
  const server = daemon();
  server.state.archived.add(7);
  server.state.joined.add(7);
  const { select } = await open(server);
  await screen.findByRole('button', { name: 'Remove from Investors' });
  await waitFor(() => expect(badge()).not.toBeNull());
  await select(9);
  await waitFor(() => expect(screen.getByRole('button', { name: '+ group' }).getAttribute('aria-disabled')).toBe('false'));
  expect(screen.queryByRole('button', { name: 'Remove from Investors' })).toBeNull();
  expect(badge()).toBeNull();
});

it('keeps a late archive answer off the next person', async () => {
  const { state, select } = await open();
  let release!: () => void;
  state.held = new Promise(resolve => { release = resolve; });
  await choose('Archive');
  await select(9);
  await waitFor(() => expect(state.reads).toContain('/api/v1/people/9/archive'));
  await act(async () => { release(); });
  // The write still took effect, so the list reloads.
  await waitFor(() => expect(listed()).toBeNull());
  expect(badge()).toBeNull();
  await openMenu();
  expect(screen.getByRole('menuitem', { name: 'Archive' })).toBeDefined();
});

it.each([
  ['answer', false, 'Archived'],
  ['refusal', true, 'This person no longer exists'],
])('shows an archive %s that arrives after leaving the person and coming back', async (_, refuse, shown) => {
  const { state, select } = await open();
  state.refuse = refuse;
  let release!: () => void;
  state.held = new Promise(resolve => { release = resolve; });
  await choose('Archive');
  await select(9);
  await select(7);
  await waitFor(() => expect(state.reads.filter(path => path === '/api/v1/people/7/archive')).toHaveLength(3));
  await act(async () => { release(); });
  await screen.findByText(shown);
});

it.each([
  ['a group joined', false],
  ['a refused group change, once,', true],
])('shows %s after leaving the person and coming back', async (_, refuse) => {
  const { state, select } = await open();
  state.refuse = refuse;
  let release!: () => void;
  state.held = new Promise(resolve => { release = resolve; });
  const idle = () => expect(screen.getByRole('button', { name: '+ group' }).getAttribute('aria-disabled')).toBe('false');
  const refusal = () => screen.queryByText("Couldn't add to the group.");
  await waitFor(idle);
  await fireEvent.click(screen.getByRole('button', { name: '+ group' }));
  await fireEvent.click(screen.getByRole('option', { name: 'Investors' }));
  await select(9);
  await select(7);
  await waitFor(idle);
  await act(async () => { release(); });
  if (!refuse) {
    await screen.findByRole('button', { name: 'Remove from Investors' });
    return;
  }
  await waitFor(() => expect(refusal()).not.toBeNull());
  await select(9);
  expect(refusal()).toBeNull();
  await select(7);
  await waitFor(idle);
  expect(refusal()).toBeNull();
});

it('reads groups and the archive state again after the person is merged or split', async () => {
  const { state, directory } = await open();
  await waitFor(() => expect(state.reads).toContain('/api/v1/people/7/archive'));
  await waitFor(() => expect(screen.getByRole('button', { name: '+ group' }).getAttribute('aria-disabled')).toBe('false'));
  state.archived.add(7);
  state.joined.add(7);
  await act(() => directory.refreshSelectedPerson());
  await screen.findByRole('button', { name: 'Remove from Investors' });
  await waitFor(() => expect(badge()).not.toBeNull());
});

it('says that an archive change was refused and leaves the header', async () => {
  const { state } = await open();
  state.refuse = true;
  await choose('Archive');
  await screen.findByText('This person no longer exists');
  expect(badge()).toBeNull();
  await openMenu();
  expect(screen.getByRole('menuitem', { name: 'Archive' })).toBeDefined();
});

it('says that the archive state did not load and reads it again on Retry', async () => {
  const server = daemon();
  server.state.archived.add(7);
  server.state.failArchiveReads = 1;
  await open(server);
  const notice = (await screen.findByText("Couldn't check whether this person is archived.")).closest<HTMLElement>('.archive-notice')!;
  expect(await openMenu()).not.toContain('Archive');
  await fireEvent.keyDown(screen.getByRole('menu'), { key: 'Escape' });
  await fireEvent.click(within(notice).getByRole('button', { name: 'Retry' }));
  await waitFor(() => expect(badge()).not.toBeNull());
  expect(document.activeElement).toBe(screen.getByRole('button', { name: 'More actions' }));
  // What a change answered stands when reading it back fails.
  server.state.failArchiveReads = 1;
  await choose('Unarchive');
  await screen.findByText("Couldn't check whether this person is archived.");
  expect(badge()).toBeNull();
  expect(await openMenu()).toContain('Archive');
});

it('offers no groups or archive for somebody not saved', async () => {
  const { state } = await open(daemon(), 'cluster:11');
  await screen.findByRole('heading', { name: 'Synthetic Candidate' });
  expect(screen.queryByRole('button', { name: '+ group' })).toBeNull();
  expect(screen.queryByRole('button', { name: 'More actions' })).toBeNull();
  expect(state.reads.filter(path => /\/(archive|groups|person-groups)$/.test(path))).toEqual([]);
});
