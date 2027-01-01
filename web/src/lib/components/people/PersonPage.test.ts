import { collection, organizationProfile } from '../../directory/entity-fixtures.test-support';
import { emptyProfile } from '../../directory/profile-fixtures.test-support';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import type { ComponentProps } from 'svelte';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import type { MessagesTable } from '../../explore/loader.svelte';
import { DirectoryController } from '../../directory/controller.svelte';
import { createAPIClient } from '../../api/client';
import { RelationshipsController, type RelationshipsMergeContext } from '../../relationships/controller.svelte';
import { emptyCalendar, personFixtureResponse } from './fixtures.test-support';
import PersonPage from './PersonPage.svelte';
import PersonHistory from './PersonHistory.svelte';
import PersonMessages from './PersonMessages.svelte';
import PersonDossier from './PersonDossier.svelte';
import FilesWorkspace from '../files/FilesWorkspace.svelte';
import { openTypeahead } from '../../../test/kit-ui';

vi.mock('./PersonHistory.svelte', { spy: true });
vi.mock('./PersonMessages.svelte', { spy: true });
vi.mock('./PersonDossier.svelte', { spy: true });
vi.mock('../files/FilesWorkspace.svelte', { spy: true });

const when = '2026-07-19T10:00:00Z';
// jsdom lays nothing out, so a test sets the page's width and reports the change itself.
let paneWidth = 0;
// The page's own binding and its scrollbars both observe it.
const observed = new Map<Element, ResizeObserverCallback[]>();
vi.stubGlobal('ResizeObserver', class {
  constructor(private callback: ResizeObserverCallback) {}
  observe(target: Element) { observed.set(target, [...observed.get(target) ?? [], this.callback]); }
  unobserve() {}
  disconnect() {}
});
async function resize(width: number): Promise<void> {
  paneWidth = width;
  const target = screen.getByRole('group', { name: 'Person page' });
  await act(() => observed.get(target)!.forEach(report => report([{ target, contentRect: { width } } as unknown as ResizeObserverEntry], {} as ResizeObserver)));
}
const tabNames = () => within(screen.getByRole('radiogroup', { name: 'Person tabs' })).getAllByRole('radio').map(tab => tab.textContent?.trim());
const checked = (name: string) => within(screen.getByRole('radiogroup', { name: 'Person tabs' })).getByRole('radio', { name }).getAttribute('aria-checked');
beforeEach(() => { paneWidth = 0; vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockImplementation(() => paneWidth); });
afterEach(() => { window.history.replaceState(null, '', '/'); vi.unstubAllEnvs(); vi.restoreAllMocks(); vi.clearAllMocks(); });

it('forwards visual search setup from files for a person', async () => {
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    if (path === '/api/v1/participants/1') return Response.json({ id: 1, display_label: 'Alice Example', identifiers: [], first_at: when, last_at: when, activity_count: 1, file_count: 0, source_counts: [] });
    if (path.endsWith('/files/search')) return Response.json({ files: [], total_count: 0, cache_revision: 'cache-rel', search_provenance: {} });
    return personFixtureResponse(path) ?? Response.json({ rows: [] });
  });
  const controller = new RelationshipsController(client, () => 'UTC');
  await controller.openTarget('cluster:1', {});
  const onConfigureVisualSearch = vi.fn();
  const view = render(PersonPage, { props: { client, directory: new DirectoryController(client), controller, onReconcilePersonMerge: (context: RelationshipsMergeContext) => controller.reconcilePersonMerge(context), target: 'cluster:1', filesOpen: true, predicate: {}, onFilesToggle: vi.fn(), onFiltersChange: vi.fn(), onConfigureVisualSearch } });
  try {
    await fireEvent.click(await screen.findByRole('button', { name: 'Set up' }));
    expect(onConfigureVisualSearch).toHaveBeenCalledTimes(1);
  } finally { view.unmount(); controller.destroy(); }
});

it('refreshes the open person after linking and profile reconciliation', async () => {
  let linked = false;
  const routes: Record<string, (request: Request) => Response | Promise<Response>> = {
    '/api/v1/participants/1': () => Response.json({ id: 1, display_label: 'Alice Example', identifiers: [], first_at: '2025-01-01T00:00:00Z', last_at: when, activity_count: 2, file_count: 0, source_counts: [] }),
    '/api/v1/relationships/1/calendar': async request => Response.json({ ...emptyCalendar((await request.json()).year), identity_revision: linked ? 2 : 1, cache_revision: 'cache-rel' }),
    '/api/v1/identity/links': () => { linked = true; return Response.json({ identity_revision: 2, cache_state: 'ready' }); },
    '/api/v1/participants/1/timeline': () => Response.json({ rows: [{ key: 'message:1', kind: 'email', match: {}, title: linked ? 'Linked message' : 'Original message', occurred_at: when, message_count: 1, participant_labels: [], participant_ids: [1], message_type: 'email', conversation_type: 'email', attachment_count: 0, attachment_size: 0, deleted_from_source: false, source_identifier: 'owner@example.com', source_type: 'gmail', source_id: 1 }], total_count: 1, cache_revision: 'cache-rel', search_provenance: {} })
  };
  const client = createAPIClient(async input => { const request = input instanceof Request ? input : new Request(input); const path = new URL(request.url).pathname; return routes[path]?.(request) ?? personFixtureResponse(path) ?? Response.json({ rows: [] }); });
  const controller = new RelationshipsController(client, () => 'UTC'); const predicate = { filters: [], presentation: 'table' as const };
  await controller.openTarget('cluster:1', predicate);
  const view = render(PersonPage, { props: { client, directory: new DirectoryController(client), controller, onReconcilePersonMerge: (context: RelationshipsMergeContext) => controller.reconcilePersonMerge(context), section: 'messages', target: 'cluster:1', filesOpen: false, predicate, onFilesToggle: vi.fn(), onFiltersChange: vi.fn() } });
  try {
    await screen.findByText('Original message');
    await controller.linkParticipants(1, 2);
    await screen.findByText('Linked message');
    linked = false;
    await controller.reconcilePersonMerge(controller.personMergeContextSnapshot());
    await screen.findByText('Original message');
  } finally { view.unmount(); controller.destroy(); }
});

it('reloads Messages after calendar revision recovery with no selected day', async () => {
  let rebuilt = false;
  const calendarYears: number[] = [];
  const timelineRequests: unknown[] = [];
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    const cacheRevision = rebuilt ? 'cache-2' : 'cache-1';
    if (path === '/api/v1/participants/1') return Response.json({ id: 1, display_label: rebuilt ? 'Refreshed person' : 'Original person', identifiers: [], first_at: '2025-01-01T00:00:00Z', last_at: when, activity_count: 1, file_count: 0, source_counts: [], cache_revision: cacheRevision });
    if (path === '/api/v1/relationships/1/calendar') {
      const { year } = await request.json();
      calendarYears.push(year);
      return Response.json({ ...emptyCalendar(year), cache_revision: cacheRevision });
    }
    if (path === '/api/v1/participants/1/timeline') {
      timelineRequests.push(await request.json());
      return Response.json({ rows: [{ key: 'message:1', kind: 'email', match: {}, title: rebuilt ? 'Refreshed message' : 'Original message', occurred_at: when, message_count: 1, participant_labels: [], participant_ids: [1], message_type: 'email', conversation_type: 'email', attachment_count: 0, attachment_size: 0, deleted_from_source: false, source_identifier: 'owner@example.com', source_type: 'gmail', source_id: 1 }], total_count: 1, cache_revision: cacheRevision, search_provenance: {} });
    }
    return personFixtureResponse(path) ?? Response.json({ rows: [] });
  });
  const controller = new RelationshipsController(client, () => 'UTC');
  const directory = new DirectoryController(client);
  const predicate = { filters: [], presentation: 'table' as const };
  await controller.openTarget('cluster:1', predicate);
  const view = render(PersonPage, { props: { client, directory, controller, section: 'messages', target: 'cluster:1', filesOpen: false, predicate, onFilesToggle: vi.fn(), onFiltersChange: vi.fn(), onReconcilePersonMerge: context => controller.reconcilePersonMerge(context) } });
  try {
    await screen.findByText('Original message');
    await waitFor(() => expect(controller.relationshipCalendar?.year).toBe(2026));
    expect(calendarYears).toEqual([2026]);
    expect(screen.queryByRole('button', { name: 'Clear date' })).toBeNull();
    rebuilt = true;
    await fireEvent.click(screen.getByRole('button', { name: 'Previous relationship year' }));
    await screen.findByRole('heading', { name: 'Refreshed person' });
    await screen.findByText('Refreshed message');
    expect(screen.queryByText('Original message')).toBeNull();
    expect(timelineRequests).toHaveLength(2);
    expect(timelineRequests.at(-1)).toMatchObject({ filters: [] });
  } finally { view.unmount(); controller.destroy(); directory.destroy(); }
});

it('refetches domain day counts when its cache revision changes', async () => {
  let rebuilt = false;
  const dayRequests: unknown[] = [];
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    if (path === '/api/v1/domains/example.com') return Response.json({ domain: 'example.com', first_at: when, last_at: when, activity_count: 1, file_count: 0, person_count: 1, source_counts: [], cache_revision: rebuilt ? 'cache-2' : 'cache-1' });
    if (path === '/api/v1/explore/groups') {
      dayRequests.push(await request.json());
      return Response.json({ rows: [{ key: '2026-07-19', label: 'Jul 19', count: rebuilt ? 2 : 1, estimated_bytes: rebuilt ? 2048 : 1024, latest_at: when, level: 'FIRST_QUARTILE' }], total_count: 1, cache_revision: rebuilt ? 'cache-2' : 'cache-1', search_provenance: {} });
    }
    return personFixtureResponse(path) ?? Response.json({ rows: [] });
  });
  const controller = new RelationshipsController(client, () => 'UTC');
  await controller.openTarget('domain:example.com', {});
  const view = render(PersonPage, { props: { client, directory: new DirectoryController(client), controller, target: 'domain:example.com', filesOpen: false, predicate: {}, onFilesToggle: vi.fn(), onFiltersChange: vi.fn(), onReconcilePersonMerge: context => controller.reconcilePersonMerge(context) } });
  try {
    await resize(1024);
    expect(tabNames()).toEqual(['Messages', 'Files', 'Details']);
    expect(screen.queryByRole('region', { name: 'Details' })).toBeNull();
    await screen.findAllByRole('button', { name: '1 message on Jul 19, 2026' });
    expect(dayRequests).toHaveLength(1);
    rebuilt = true;
    await controller.openTarget('domain:example.com', {});
    await waitFor(() => expect(dayRequests).toHaveLength(2));
    await screen.findAllByRole('button', { name: '2 messages on Jul 19, 2026' });
  } finally { view.unmount(); controller.destroy(); }
});

it('opening Files drops the selected day from the conversation reader', async () => {
  const at = '2026-07-18T10:00:00Z';
  vi.stubEnv('TZ', 'UTC');
  const conversations: URL[] = [];
  const timelines: unknown[] = [];
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const url = new URL(request.url);
    if (url.pathname === '/api/v1/participants/1') return Response.json({ id: 1, display_label: 'Alice Example', identifiers: [], first_at: at, last_at: at, activity_count: 1, file_count: 0, source_counts: [], cache_revision: 'cache-1' });
    if (url.pathname === '/api/v1/relationships/1/calendar') return Response.json({ ...emptyCalendar(2026), days: [{ date: '2026-07-18', total: 1, email: 0, chat: 1, meetings: 0, sent: 0, received: 1, modality_mask: 2, level: 'FIRST_QUARTILE' }] });
    if (url.pathname === '/api/v1/participants/1/timeline') {
      timelines.push(await request.json());
      return Response.json({ rows: [{ key: 'conversation:2', kind: 'conversation', title: 'Saved conversation', occurred_at: at, first_at: at, message_type: 'slack', conversation_type: 'chat', source_id: 1, source_type: 'slack', source_identifier: 'owner@example.com', participant_labels: [], participant_ids: [], attachment_count: 0, attachment_size: 0, message_count: 1, deleted_from_source: false, conversation_id: 2, anchor_message_id: 2, match: {} }], total_count: 1, cache_revision: 'cache-1', search_provenance: {} });
    }
    if (url.pathname === '/api/v1/conversations/2') {
      conversations.push(url);
      return Response.json({ id: 2, messages: [{ id: 2, conversation_id: 2, subject: 'Saved conversation', sent_at: at, message_type: 'slack', from: 'Alice Example', to: [], body: 'Conversation body', snippet: 'Conversation body', attachments: [] }], anchor_id: 2, total: 1, has_before: false, has_after: false });
    }
    if (url.pathname === '/api/v1/cli/accounts') return Response.json({ accounts: [] });
    if (url.pathname.endsWith('/files/search')) return Response.json({ files: [], total_count: 0, cache_revision: 'cache-1', search_provenance: {} });
    return personFixtureResponse(url.pathname) ?? Response.json({ rows: [] });
  });
  const controller = new RelationshipsController(client, () => 'UTC');
  await controller.openTarget('cluster:1', {});
  const props = { client, directory: new DirectoryController(client), controller, onReconcilePersonMerge: (context: RelationshipsMergeContext) => controller.reconcilePersonMerge(context), section: 'messages' as const, target: 'cluster:1', filesOpen: false, predicate: {}, onFilesToggle: vi.fn(), onFiltersChange: vi.fn() };
  const view = render(PersonPage, { props });
  try {
    await fireEvent.click((await screen.findAllByRole('button', { name: '1 message on Jul 18, 2026' }))[0]);
    const grid = await screen.findByRole('grid', { name: 'Messages results' });
    await waitFor(() => expect(grid.getAttribute('aria-busy')).toBe('false'));
    await fireEvent.click(await within(grid).findByText('Saved conversation'));
    await screen.findByText('Conversation body');
    expect(conversations.at(-1)?.searchParams.get('start')).toBe('2026-07-18T00:00:00.000Z');
    await fireEvent.click(screen.getByRole('radio', { name: 'Files' }));
    await view.rerender({ ...props, filesOpen: true });
    await screen.findByRole('grid', { name: 'Files results' });
    await fireEvent.click(screen.getByRole('radio', { name: 'Messages' }));
    await view.rerender(props);
    await screen.findByText('Conversation body');
    expect(conversations).toHaveLength(2);
    expect(screen.queryByRole('button', { name: 'Clear date' })).toBeNull();
    expect(timelines.at(-1)).toMatchObject({ filters: [] });
    expect(conversations.at(-1)?.searchParams.get('start')).toBeNull();
    expect(conversations.at(-1)?.searchParams.get('end')).toBeNull();
  } finally { view.unmount(); controller.destroy(); }
});

it.each([
  { name: 'filtered activity failure', missing: false, activity: 9, filtered: true, message: 'Filtered activity is unavailable.', retries: 1, calendar: true },
  { name: 'draft with no messages', missing: false, activity: 0, filtered: false, message: 'No messages with Synthetic contact yet', retries: 0, calendar: false },
  { name: 'missing person', missing: true, activity: 0, filtered: false, message: 'Person or domain not found', retries: 0, calendar: false }
])('shows the observed person notice and calendar state: $name', async ({ missing, activity, filtered, message, retries, calendar }) => {
  const predicate = filtered ? { filters: [{ dimension: 'source' as const, values: ['2'] }] } : {};
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    if (path === '/api/v1/participants/1' && missing) return Response.json({ error: 'participant_not_found' }, { status: 404 });
    if (path === '/api/v1/participants/1') return Response.json({ id: 1, display_label: 'Synthetic contact', identifiers: [], ...(activity ? { first_at: when, last_at: when } : {}), activity_count: activity, file_count: 0, source_counts: [] });
    if (path === '/api/v1/participants/1/summary') return Response.json({ error: 'analytical_cache_unavailable', readiness: 'stale', recovery_action: '', message: 'Filtered activity is unavailable.' }, { status: 503 });
    if (path === '/api/v1/relationships/1/calendar') return Response.json(emptyCalendar((await request.json()).year));
    return personFixtureResponse(path) ?? Response.json({ rows: [] });
  });
  const controller = new RelationshipsController(client, () => 'UTC');
  await controller.openTarget('cluster:1', predicate);
  const view = render(PersonPage, { props: { client, directory: new DirectoryController(client), controller, onReconcilePersonMerge: (context: RelationshipsMergeContext) => controller.reconcilePersonMerge(context), section: 'messages', target: 'cluster:1', filesOpen: false, predicate, onFilesToggle: vi.fn(), onFiltersChange: vi.fn() } });
  try {
    if (!missing) await screen.findByRole('heading', { name: 'Synthetic contact' });
    if (!missing && !calendar) await fireEvent.click(screen.getByRole('radio', { name: 'Details' }));
    expect(await screen.findByText(message)).toBeDefined();
    expect(Boolean(screen.queryByRole('region', { name: 'Relationship activity calendar' }))).toBe(calendar);
    if (calendar) await fireEvent.click(screen.getByRole('radio', { name: 'Details' }));
    expect(screen.queryAllByRole('button', { name: 'Retry' })).toHaveLength(retries);
  } finally { view.unmount(); controller.destroy(); }
});

it('keeps Back to People available after an observed person fails to load', async () => {
  const client = createAPIClient(async () => Response.json({ error: 'internal_error', message: 'Could not load this person.' }, { status: 500 }));
  const controller = new RelationshipsController(client, () => 'UTC');
  await controller.openTarget('cluster:1', {});
  const onBack = vi.fn();
  const view = render(PersonPage, { props: { client, directory: new DirectoryController(client), controller, target: 'cluster:1', filesOpen: false, predicate: {}, onFilesToggle: vi.fn(), onFiltersChange: vi.fn(), onReconcilePersonMerge: context => controller.reconcilePersonMerge(context), onBack } });
  try {
    await fireEvent.click(await screen.findByRole('button', { name: 'Back to People' }));
    expect(onBack).toHaveBeenCalledOnce();
  } finally { view.unmount(); controller.destroy(); }
});

it.each([
  { editing: false, name: 'keeps Timeline selected after a delayed unfiltered summary' },
  { editing: true, name: 'preserves explicit Details and its draft after a delayed unfiltered summary' },
])('$name', async ({ editing }) => {
  const person = { id: 7, revision: 1, display_name: 'Saved Person', participant_ids: [1], vcard_uid: 'saved-7', created_at: when, updated_at: when };
  let release!: (response: Response) => void;
  const pending = new Promise<Response>(resolve => release = resolve);
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input); const path = new URL(request.url).pathname;
    if (path === '/api/v1/participants/1') return pending;
    if (path === '/api/v1/people/7') return Response.json(person, { headers: { ETag: '"person-7-r1"' } });
    if (path.endsWith('/profile')) return Response.json(emptyProfile(person), { headers: { ETag: '"person-7-r1"' } });
    if (path.endsWith('/attribute-definitions')) return Response.json({ definitions: [] });
    if (path.endsWith('/attributes')) return Response.json({ person_id: 7, attributes: [] });
    if (path.endsWith('/contact-state')) return Response.json({ person_id: 7, cadence_status: 'unknown', interaction_count: 0, computed_at: when, stale: true });
    if (path.endsWith('/employments')) return Response.json({ employments: [] });
    if (path.endsWith('/organizations')) return Response.json({ organizations: [], total: 0, limit: 50, offset: 0 });
    if (path.endsWith('/relationships')) return Response.json({ relationships: [] });
    if (path.endsWith('/network')) return Response.json({ root_person_id: 7, depth: 1, nodes: [], edges: [], truncated: false });
    return personFixtureResponse(path) ?? Response.json({ rows: [] });
  });
  const directory = new DirectoryController(client); const controller = new RelationshipsController(client, () => 'UTC');
  await directory.loadSelection(7);
  const opening = controller.openTarget('cluster:1', {});
  const view = render(PersonPage, { props: { client, directory, controller, durablePersonID: 7, target: 'cluster:1', filesOpen: false, predicate: {}, onFilesToggle: vi.fn(), onFiltersChange: vi.fn(), onReconcilePersonMerge: context => controller.reconcilePersonMerge(context) } });
  try {
    if (editing) {
      await fireEvent.click(screen.getByRole('radio', { name: 'Details' }));
      const addPhone = await screen.findByRole('button', { name: 'Add phone' });
      expect(addPhone).toHaveProperty('disabled', false);
      await fireEvent.click(addPhone);
      await fireEvent.input(screen.getByRole('textbox', { name: 'Contact value' }), { target: { value: '+1 202 555 0199' } });
    }
    await act(async () => { release(Response.json({ id: 1, display_label: 'Saved Person', identifiers: [], profile: person, first_at: when, last_at: when, activity_count: 1, file_count: 0, source_counts: [] })); await opening; });
    expect(screen.getByRole('radio', { name: editing ? 'Details' : 'Timeline' }).getAttribute('aria-checked')).toBe('true');
    if (editing) expect(screen.getByRole('textbox', { name: 'Contact value' })).toHaveProperty('value', '+1 202 555 0199');
  } finally { view.unmount(); controller.destroy(); directory.destroy(); }
});

it.each([
  { activity: 50, bindings: [1], saved: true, reference: 'person:7' },
  { activity: 0, bindings: [1], saved: true, reference: 'person:7' },
  { activity: 0, bindings: [], saved: true, reference: 'person:7' },
  { activity: 50, bindings: [1], saved: false, reference: 'participant:1' },
])('opens on the timeline of $reference (activity=$activity, bindings=$bindings)', async ({ activity, bindings, saved, reference }) => {
  const person = { id: 7, revision: 1, display_name: 'Saved Person', participant_ids: bindings, vcard_uid: 'saved-7', created_at: when, updated_at: when };
  const summary = { id: 1, display_label: 'Saved Person', identifiers: [], ...(saved ? { profile: person } : {}), first_at: when, last_at: when, activity_count: activity, file_count: 0, source_counts: [], cache_revision: 'cache-1' };
  const predicate = { filters: saved ? [{ dimension: 'source' as const, values: ['999'] }] : [], presentation: 'table' as const };
  const paths: string[] = [];
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input); const path = new URL(request.url).pathname;
    paths.push(path);
    if (path === '/api/v1/participants/1') return activity > 0 ? Response.json(summary) : Response.json({ error: 'participant_not_found', message: 'Participant cluster not found' }, { status: 404 });
    if (path.endsWith('/summary')) return Response.json({ error: 'participant_not_found', message: 'Participant cluster not found in the active analytical context' }, { status: 404 });
    if (path === '/api/v1/relationships/1/calendar') return Response.json({ participant_id: 1, canonical_id: 1, year: (await request.json()).year, timezone: 'UTC', days: [], annual: [], current: { temperature: 50, rank: 1, population: 1, raw_score: 1, signals: { sent_signal: 1, received_volume: 0, meeting_signal: 0, modalities: 1 } }, peak_temperature: 50, peak_year: 2026, scoring_timezone: 'UTC', score_version: 1, effective_date: '2026-07-19', cache_revision: 'cache-1', identity_revision: 1 });
    if (path.endsWith('/timeline')) return Response.json({ rows: [], total_count: 0, cache_revision: 'cache-1', search_provenance: {} });
    if (path === '/api/v1/people/7') return Response.json(person, { headers: { ETag: '"person-7-r1"' } });
    if (path.endsWith('/profile')) return Response.json(emptyProfile(person), { headers: { ETag: '"person-7-r1"' } });
    if (path.endsWith('/attributes')) return Response.json({ person_id: 7, attributes: [] });
    if (path.endsWith('/attribute-definitions')) return Response.json({ definitions: [] });
    if (path.endsWith('/contact-state')) return Response.json({ person_id: 7, cadence_status: 'unknown', interaction_count: activity, computed_at: when, stale: false });
    if (path.endsWith('/employments')) return Response.json({ employments: [] });
    if (path.endsWith('/relationships')) return Response.json({ relationships: [] });
    if (path.endsWith('/network')) return Response.json({ root_person_id: 7, depth: 1, nodes: [], edges: [], truncated: false });
    return personFixtureResponse(path) ?? Response.json({ rows: [] });
  });
  const directory = new DirectoryController(client), controller = new RelationshipsController(client, () => 'UTC');
  const target = bindings.length ? 'cluster:1' : null;
  if (saved) await directory.loadSelection(7);
  if (target) await controller.openTarget(target, predicate);
  const view = render(PersonPage, { props: { client, directory, controller, durablePersonID: saved ? 7 : null, target, filesOpen: false, predicate, onFilesToggle: vi.fn(), onFiltersChange: vi.fn(), onReconcilePersonMerge: context => controller.reconcilePersonMerge(context) } });
  try {
    expect(checked('Timeline')).toBe('true');
    expect(vi.mocked(PersonHistory).mock.calls.at(-1)![1].reference).toBe(reference);
    expect(tabNames()).toEqual(['Timeline', 'Messages', 'Details', 'Files', ...(saved ? ['Dossier'] : [])]);
    expect(paths.filter(path => path.startsWith('/api/v1/relationships/') && path.endsWith('/timeline'))).toEqual([]);
    if (!saved) return;
    await fireEvent.click(screen.getByRole('radio', { name: 'Messages' }));
    expect(await screen.findByText('No items match this view')).toBeDefined();
    expect(screen.queryByText('Relationship activity has not loaded.')).toBeNull();
    expect(Boolean(screen.queryByRole('region', { name: 'Relationship activity calendar' }))).toBe(activity > 0);
  } finally { view.unmount(); controller.destroy(); directory.destroy(); }
});

it.each([true, false])('reads jobs once and prepares organizations only in Dossier (filesOpen=%s)', async filesOpen => {
  const saved = { id: 7, revision: 1, display_name: 'Avery Example', participant_ids: [], vcard_uid: 'person-7', created_at: when, updated_at: when };
  const paths: string[] = [];
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    paths.push(path);
    if (path === '/api/v1/people/7') return Response.json(saved, { headers: { ETag: '"person-7-r1"' } });
    if (path === '/api/v1/people/7/profile') return Response.json(emptyProfile(saved), { headers: { ETag: '"person-7-r1"' } });
    if (path === '/api/v1/people/7/employments') return collection();
    if (path === '/api/v1/organizations/21') return Response.json(organizationProfile());
    return personFixtureResponse(path) ?? Response.json({ rows: [] });
  });
  const controller = new RelationshipsController(client, () => 'UTC'), directory = new DirectoryController(client);
  const opening = directory.loadSelection(7);
  const view = render(PersonPage, { props: { client, directory, controller, section: 'dossier', target: null, durablePersonID: 7, filesOpen, predicate: {}, onFilesToggle: vi.fn(), onFiltersChange: vi.fn(), onReconcilePersonMerge: context => controller.reconcilePersonMerge(context) } });
  try {
    await act(async () => { await opening; });
    expect(await screen.findByText('Engineer at Synthetic Org')).toBeDefined();
    expect(paths.filter(path => path.endsWith('/employments'))).toHaveLength(1);
    expect(paths.filter(path => path.endsWith('/organizations/21'))).toHaveLength(filesOpen ? 0 : 1);
    expect(checked('Dossier')).toBe(String(!filesOpen));
  } finally { view.unmount(); controller.destroy(); directory.destroy(); }
});

it('reports a stale header edit in the header while Details is open', async () => {
  const saved = { id: 7, revision: 1, display_name: 'Avery Example', participant_ids: [], vcard_uid: 'person-7', created_at: when, updated_at: when };
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    if (request.method === 'PATCH') return Response.json({ error: 'person_revision_conflict', message: 'stale revision' }, { status: 409 });
    if (path === '/api/v1/people/7') return Response.json(saved, { headers: { ETag: '"person-7-r1"' } });
    if (path === '/api/v1/people/7/profile') return Response.json(emptyProfile(saved), { headers: { ETag: '"person-7-r1"' } });
    if (path === '/api/v1/people/7/attributes') return Response.json({ person_id: 7, attributes: [] });
    if (path === '/api/v1/attribute-definitions') return Response.json({ definitions: [] });
    if (path === '/api/v1/people/7/employments') return Response.json({ employments: [] });
    return personFixtureResponse(path) ?? Response.json({ rows: [] });
  });
  const controller = new RelationshipsController(client, () => 'UTC'), directory = new DirectoryController(client);
  await directory.loadSelection(7);
  const view = render(PersonPage, { props: { client, directory, controller, target: null, durablePersonID: 7, filesOpen: false, predicate: {}, onFilesToggle: vi.fn(), onFiltersChange: vi.fn(), onReconcilePersonMerge: context => controller.reconcilePersonMerge(context) } });
  try {
    await fireEvent.click(screen.getByRole('radio', { name: 'Details' }));
    const header = screen.getByRole('heading', { level: 2, name: 'Avery Example' }).closest('header')!;
    await fireEvent.click(within(header).getByRole('button', { name: '+ tag' }));
    const field = within(header).getByRole('textbox', { name: 'Add tags' });
    await fireEvent.input(field, { target: { value: 'climbing' } });
    await fireEvent.keyDown(field, { key: 'Enter' });
    await waitFor(() => expect(header.nextElementSibling?.textContent).toContain('This person changed since you opened it.'));
    // Details, on the same controller, does not repeat it.
    await waitFor(() => expect(screen.getAllByText('This person changed since you opened it.')).toHaveLength(1));
  } finally { view.unmount(); controller.destroy(); directory.destroy(); }
});

function savedPersonPage(props: Partial<ComponentProps<typeof PersonPage>> = {}, route?: (request: Request) => Promise<Response | undefined>) {
  const person = { id: 7, revision: 1, display_name: 'Avery Example', participant_ids: [1], vcard_uid: 'person-7', created_at: when, updated_at: when };
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    const routed = await route?.(request);
    if (routed) return routed;
    if (path === '/api/v1/participants/1') return Response.json({ id: 1, display_label: 'Avery Example', identifiers: [], profile: person, first_at: when, last_at: when, activity_count: 1, file_count: 0, source_counts: [], cache_revision: 'cache-1' });
    if (path === '/api/v1/relationships/1/calendar') return Response.json(emptyCalendar(2026));
    if (path === '/api/v1/people/7') return Response.json(person, { headers: { ETag: '"person-7-r1"' } });
    if (path === '/api/v1/people/7/profile') return Response.json(emptyProfile(person), { headers: { ETag: '"person-7-r1"' } });
    if (path === '/api/v1/people/7/attributes') return Response.json({ person_id: 7, attributes: [] });
    if (path === '/api/v1/attribute-definitions') return Response.json({ definitions: [] });
    if (path === '/api/v1/people/7/employments') return Response.json({ employments: [] });
    return personFixtureResponse(path) ?? Response.json({ rows: [], total_count: 0, cache_revision: 'cache-1', search_provenance: {} });
  });
  const controller = new RelationshipsController(client, () => 'UTC'), directory = new DirectoryController(client);
  return Promise.all([directory.loadSelection(7), controller.openTarget('cluster:1', {})]).then(() => {
    const view = render(PersonPage, { props: { client, directory, controller, target: 'cluster:1', filesOpen: false, predicate: {}, onFilesToggle: vi.fn(), onFiltersChange: vi.fn(), onReconcilePersonMerge: (context: RelationshipsMergeContext) => controller.reconcilePersonMerge(context), ...props } });
    return () => { view.unmount(); controller.destroy(); directory.destroy(); };
  });
}

it('shows Details beside the tabs when wide, keeping the open section and a Details draft across widths', async () => {
  paneWidth = 600;
  let table: MessagesTable | undefined;
  const close = await savedPersonPage({ onMessagesTableChange: value => table = value });
  try {
    expect(tabNames()).toEqual(['Timeline', 'Messages', 'Details', 'Files', 'Dossier']);
    expect(screen.queryByRole('region', { name: 'Details' })).toBeNull();
    await fireEvent.click(screen.getByRole('button', { name: 'Open details' }));
    expect(checked('Details')).toBe('true');
    await fireEvent.click(await screen.findByRole('button', { name: 'Add phone' }));
    const draft = screen.getByRole('textbox', { name: 'Contact value' });
    await fireEvent.input(draft, { target: { value: '+1 202 555 0199' } });

    await resize(1024);
    expect(tabNames()).toEqual(['Timeline', 'Messages', 'Files', 'Dossier']);
    expect(checked('Timeline')).toBe('true');
    const details = screen.getByRole('region', { name: 'Details' });
    expect(within(details).getByRole('textbox', { name: 'Contact value' })).toBe(draft);
    await fireEvent.click(screen.getByRole('button', { name: 'Open details' }));
    expect(document.activeElement).toBe(details);

    await resize(600);
    expect(checked('Details')).toBe('true');
    expect(screen.getByRole('textbox', { name: 'Contact value' })).toBe(draft);
    expect(draft).toHaveProperty('value', '+1 202 555 0199');

    await fireEvent.click(screen.getByRole('radio', { name: 'Messages' }));
    const messages = vi.mocked(PersonMessages).mock.calls.length;
    await resize(1024);
    await resize(600);
    expect(checked('Messages')).toBe('true');
    expect(vi.mocked(PersonMessages).mock.calls).toHaveLength(messages);

    // Under Details the list stays mounted, but neither Escape nor the shell's reader controls reach it.
    const shown = table!;
    await act(() => shown.openRow({ key: 'conversation:2' } as Parameters<MessagesTable['openRow']>[0]));
    await fireEvent.click(screen.getByRole('radio', { name: 'Details' }));
    expect(table).toBeUndefined();
    expect(await fireEvent.keyDown(document.body, { key: 'Escape' })).toBe(true);
    expect(shown.state.current.selectedRow).toBe('conversation:2');
    await resize(1024);
    expect(checked('Messages')).toBe('true');
    expect(table?.state).toBe(shown.state);
    expect(vi.mocked(PersonMessages).mock.calls).toHaveLength(messages);
    expect(await fireEvent.keyDown(document.body, { key: 'Escape' })).toBe(false);
    expect(shown.state.current.selectedRow).toBeNull();
  } finally { close(); }
});

it.each([
  { tab: 'Timeline', component: PersonHistory, props: {} },
  { tab: 'Messages', component: PersonMessages, props: { section: 'messages' as const } },
  { tab: 'Files', component: FilesWorkspace, props: { filesOpen: true } },
  { tab: 'Dossier', component: PersonDossier, props: { section: 'dossier' as const } },
])('keeps $tab mounted under Details and shows it again once wide', async ({ tab, component, props }) => {
  paneWidth = 600;
  const close = await savedPersonPage(props);
  try {
    await waitFor(() => expect(component).toHaveBeenCalled());
    const mounts = vi.mocked(component).mock.calls.length;
    const section = document.querySelector<HTMLElement>('[data-scroll-pane]')!;
    await fireEvent.click(screen.getByRole('radio', { name: 'Details' }));
    expect(section.hidden).toBe(true);
    await resize(1024);
    expect(section.hidden).toBe(false);
    expect(checked(tab)).toBe('true');
    expect(vi.mocked(component).mock.calls).toHaveLength(mounts);
  } finally { close(); }
});

it('opens timeline items through the page handlers and a timeline day in Messages', async () => {
  const onOpenFileItem = vi.fn(), onOpenFileConversation = vi.fn(), onOpenMeeting = vi.fn();
  const close = await savedPersonPage({ onOpenFileItem, onOpenFileConversation, onOpenMeeting });
  try {
    const history = vi.mocked(PersonHistory).mock.calls.at(-1)![1];
    history.onOpenMessage!(41);
    history.onOpenConversation!(3);
    history.onOpenConversation!(3, 42);
    history.onOpenMeeting!(43);
    expect(onOpenFileItem.mock.calls).toEqual([['recording:41'], ['conversation:3']]);
    expect(onOpenFileConversation).toHaveBeenCalledWith('conversation:3', 42, 3);
    expect(onOpenMeeting).toHaveBeenCalledWith({ message_id: 43 });
    await act(() => history.onOpenDay!('2026-07-18'));
    expect(checked('Messages')).toBe('true');
    expect(await screen.findByRole('button', { name: 'Clear date' })).toBeDefined();
  } finally { close(); }
});

it('drops the open message when a timeline day opens Messages', async () => {
  const at = '2026-07-18T10:00:00Z';
  vi.stubEnv('TZ', 'UTC');
  const close = await savedPersonPage({}, async request => {
    const path = new URL(request.url).pathname;
    if (path === '/api/v1/timeline') return Response.json({ mode: 'relationship', now: when, timezone: 'UTC', timezone_is_default: false, window: { from: '2026-07-19', to: '2026-07-19' }, history: [{ ref: 'msg:3', anchor_ref: 'msg:3', kind: 'message', time: '2026-07-17T10:00:00Z', open: [] }] });
    if (path === '/api/v1/participants/1/timeline') {
      // The chosen day holds no messages; without a day the list holds one from another date.
      const day = (await request.json()).filters?.length;
      return Response.json({ rows: day ? [] : [{ key: 'conversation:2', kind: 'conversation', title: 'Saved conversation', occurred_at: at, first_at: at, message_type: 'slack', conversation_type: 'chat', source_id: 1, source_type: 'slack', source_identifier: 'owner@example.com', participant_labels: [], participant_ids: [], attachment_count: 0, attachment_size: 0, message_count: 1, deleted_from_source: false, conversation_id: 2, anchor_message_id: 2, match: {} }], total_count: day ? 0 : 1, cache_revision: 'cache-1', search_provenance: {} });
    }
    if (path === '/api/v1/conversations/2') return Response.json({ id: 2, messages: [{ id: 2, conversation_id: 2, subject: 'Saved conversation', sent_at: at, message_type: 'slack', from: 'Avery Example', to: [], body: 'Conversation body', snippet: 'Conversation body', attachments: [] }], anchor_id: 2, total: 1, has_before: false, has_after: false });
    if (path === '/api/v1/cli/accounts') return Response.json({ accounts: [] });
  });
  try {
    await fireEvent.click(screen.getByRole('radio', { name: 'Messages' }));
    await fireEvent.click(await screen.findByText('Saved conversation'));
    await screen.findByText('Conversation body');
    await fireEvent.click(screen.getByRole('radio', { name: 'Timeline' }));
    await fireEvent.click(await screen.findByRole('button', { name: /^Messages on Jul 17/ }));
    expect(checked('Messages')).toBe('true');
    const grid = await screen.findByRole('grid', { name: 'Messages results' });
    await waitFor(() => expect(grid.getAttribute('aria-busy')).toBe('false'));
    expect(screen.queryByText('The selected entry is no longer available in this context.')).toBeNull();
    expect(screen.queryByText('Conversation body')).toBeNull();
  } finally { close(); }
});
