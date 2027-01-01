import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';
import { createAPIClient } from '../../api/client';
import { requestOf } from '../../directory/entity-fixtures.test-support';
import type { DirectoryProfileController } from '../../directory/profile-controller.svelte';
import ResearchCard from './ResearchCard.svelte';

const provider = { name: 'exa-default', fingerprint: 'abc', consent: true, waiting: false };
const source = { id: 9, canonical_url: 'https://directory.example.test/alex', title: 'Alex Example', publisher: 'Example Directory' };
const finding = { decision_key: 'd1', target_kind: 'attribute', target_key: 'location', label: 'Location', value: 'Example City', action: 'retained', still_current: false, citation_ids: [9] };

function attempt(id: number, overrides: Record<string, unknown> = {}, state: Record<string, unknown> = {}) {
  return {
    attempt: { id, state: 'succeeded', profile_fingerprint: 'abc', created_at: '2026-01-02T12:00:00Z', ...state },
    provider: 'exa-default', outcome: 'Found', findings: [finding], citations: [source], sources: [], ...overrides,
  };
}

function page(attempts: unknown[] = [], providers: unknown[] = [provider], enabled = true) {
  return { enrichment_enabled: enabled, providers, attempts };
}

const profile = {
  canWriteProfile: true, draft: null,
  definitions: [{ universal_id: 'location', is_sensitive: false }],
  structuredProfile: { contact_points: [] as unknown[] },
};

function mount(answers: (Response | object)[], props: Record<string, unknown> = {}) {
  const calls: Request[] = [];
  const onChanged = vi.fn();
  const onAnnounce = vi.fn();
  let last: Response | object = page();
  const client = createAPIClient(async input => {
    calls.push(requestOf(input));
    last = answers.shift() ?? last;
    return last instanceof Response ? last.clone() : Response.json(last);
  });
  const view = render(ResearchCard, {
    client, personID: 7, onChanged, onAnnounce, profile: profile as unknown as DirectoryProfileController, ...props,
  });
  return { view, calls, onChanged, onAnnounce };
}

const button = (name: string | RegExp) => screen.getByRole<HTMLButtonElement>('button', { name });
const unavailable = (name: string) => button(name).getAttribute('aria-disabled') === 'true';

afterEach(() => {
  vi.restoreAllMocks();
  vi.useRealTimers();
});

it.each(['mount', 'start'])('shows a lookup waiting after %s, then its result, and stops reading', async mode => {
  vi.useFakeTimers();
  const waiting = page([], [{ ...provider, waiting: true, notice: 'Lookups wait because there is no API key for exa-default. Add one in Settings > People.' }]);
  const { calls, onChanged, onAnnounce } = mount([
    ...(mode === 'start' ? [page(), Response.json({ run_id: 3 }, { status: 202 })] : []),
    waiting, page([attempt(1)]),
  ]);
  await vi.advanceTimersByTimeAsync(0);
  if (mode === 'start') {
    await fireEvent.click(button('Look up'));
    await vi.advanceTimersByTimeAsync(0);
    expect(onAnnounce.mock.calls).toEqual([['Lookup started.']]);
    onChanged.mockClear();
  }
  expect(screen.getByText('exa-default · Waiting to start')).toBeDefined();
  expect(screen.getByText('Lookups wait because there is no API key for exa-default. Add one in Settings > People.')).toBeDefined();
  expect(unavailable('Look up')).toBe(true);
  await vi.advanceTimersByTimeAsync(5000);
  expect(screen.getByText('Found 1 detail')).toBeDefined();
  expect(screen.queryByText(/Waiting/)).toBeNull();
  expect(unavailable('Look up again')).toBe(false);
  expect(onChanged).toHaveBeenCalledTimes(1);
  const reads = calls.length;
  await vi.advanceTimersByTimeAsync(15000);
  expect(calls).toHaveLength(reads);
});

it('spins on an unfinished attempt instead of adding a waiting row', async () => {
  mount([page([attempt(1, { outcome: 'Waiting for the provider', findings: [], citations: [] }, { state: 'pending' })], [{ ...provider, waiting: true }])]);
  expect(await screen.findByText('Waiting for the provider')).toBeDefined();
  expect(screen.queryByText(/Waiting to start/)).toBeNull();
  expect(document.querySelector('.kit-spinner')).not.toBeNull();
});

it('keeps an unfinished lookup in sight when another provider finished after it', async () => {
  const pending = attempt(1, { outcome: 'Waiting for the provider', findings: [], citations: [] }, { state: 'pending' });
  mount([page([attempt(2, { provider: 'Second' }, { profile_fingerprint: 'def' }), pending], [{ ...provider, waiting: true }])]);
  expect(await screen.findByText('exa-default · Waiting for the provider')).toBeDefined();
});

it('says once that nothing was saved, and per finding otherwise', async () => {
  const second = { ...finding, decision_key: 'd2', label: 'Role', value: 'Engineer', target_kind: 'employment', target_key: 'system:employment' };
  const { view } = mount([page([attempt(1, { findings: [finding, second] })])]);
  expect(await screen.findByText("Nothing was saved from this lookup. Details are saved only when other evidence, such as your mail, supports them.")).toBeDefined();
  expect(screen.getAllByText('Source 1')).toHaveLength(2);
  view.unmount();

  mount([page([attempt(1, { findings: [finding, { ...second, action: 'applied', still_current: true }, { ...second, decision_key: 'd3', action: 'applied' }] })])]);
  expect(await screen.findByText('Not saved from this lookup · Source 1')).toBeDefined();
  expect(screen.getByText('Saved · Source 1')).toBeDefined();
  expect(screen.getByText('Saved at the time, updated since · Source 1')).toBeDefined();
  expect(screen.queryByText(/Nothing was saved from/)).toBeNull();
});

it('hides a sensitive value, or one whose field did not load, until asked', async () => {
  mount([page([attempt(1)])], { profile: { ...profile, definitions: [] } });
  expect(await screen.findByText('Hidden')).toBeDefined();
  expect(screen.queryByText('Example City')).toBeNull();
  await fireEvent.click(button('Show Location'));
  expect(screen.getByText('Example City')).toBeDefined();
  await fireEvent.click(button('Hide Location'));
  expect(screen.queryByText('Example City')).toBeNull();
});

it.each([201, 409])('saves a cited page as a link, keeping focus on its row (%i)', async status => {
  const { calls, onAnnounce, onChanged } = mount([
    page([attempt(1)]), Response.json(status === 409 ? { error: 'contact_point_exists' } : {}, { status }), page([attempt(1)]),
  ]);
  const save = await screen.findByRole('button', { name: 'Save as link: Alex Example' });
  expect(screen.getByText('Example Directory · directory.example.test')).toBeDefined();
  expect(screen.getByText('Saving a link cancels a waiting lookup and can start another paid one.')).toBeDefined();
  save.focus();
  await fireEvent.click(save);
  expect(await screen.findByText('Saved as a link')).toBeDefined();
  expect(calls[1]!.url).toContain('/research/citations/9/link');
  expect(screen.queryByText(/Saving a link cancels/)).toBeNull();
  await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('link', { name: 'Alex Example' })));
  expect(onAnnounce.mock.calls).toEqual([['Saved as a link.']]);
  expect(onChanged).toHaveBeenCalledTimes(1);
});

it('shows an already saved link, and folds pages that were only checked', async () => {
  const other = 'https://other.example.test/page';
  mount([page([attempt(1, { sources: [{ canonical_url: source.canonical_url, outcome: 'cited' }, { canonical_url: other, outcome: 'failed' }] })])], {
    profile: { ...profile, structuredProfile: { contact_points: [{ address_kind: 'url', normalized_value: source.canonical_url }] } },
  });
  expect(await screen.findByText('Saved as a link')).toBeDefined();
  expect(screen.queryByRole('button', { name: /^Save as link/ })).toBeNull();
  await fireEvent.click(screen.getByText('Other pages checked (1)'));
  expect(screen.getByRole('link', { name: other }).getAttribute('target')).toBe('_blank');
});

it('says when a provider lists no pages', async () => {
  mount([page([attempt(1, { citations: [], findings: [{ ...finding, citation_ids: [] }] })])]);
  expect(await screen.findByText("The provider didn't say which pages it used.")).toBeDefined();
});

it.each([true, false])('warns that saving a link can cost only while lookups are on: %s', async enabled => {
  mount([page([attempt(1)], enabled ? [provider] : [], enabled)]);
  expect(await screen.findByRole('button', { name: /^Save as link/ })).toBeDefined();
  expect(screen.queryByText(/can start another paid one/) !== null).toBe(enabled);
});

it('shows the server refusal once', async () => {
  mount([page(), Response.json({ message: 'A provider call is running.' }, { status: 409 }), page()]);
  await fireEvent.click(await screen.findByRole('button', { name: 'Look up' }));
  expect((await screen.findByRole('alert')).textContent).toContain('A provider call is running.');
  expect(screen.getAllByRole('alert')).toHaveLength(1);
});

it('offers to keep an untracked person updated, then starts the lookup', async () => {
  const { calls, onAnnounce } = mount([
    page(), Response.json({ error: 'research_not_tracked' }, { status: 409 }), page(),
    { tracked: true }, Response.json({ run_id: 2 }, { status: 202 }), page([], [{ ...provider, waiting: true }]),
  ]);
  await fireEvent.click(await screen.findByRole('button', { name: 'Look up' }));
  expect(await screen.findByText(/looks up only people it keeps updated/)).toBeDefined();
  expect(screen.queryByRole('alert')).toBeNull();
  await fireEvent.click(button('Keep updated and look up'));
  expect(await screen.findByText('exa-default · Waiting to start')).toBeDefined();
  expect(calls.filter(call => call.method !== 'GET').map(call => new URL(call.url).pathname.split('/people/7/')[1]))
    .toEqual(['research/runs', 'tracking', 'research/runs']);
  await waitFor(() => expect(onAnnounce.mock.calls).toEqual([['Lookup started.']]));
});

it.each([
  [{ removed: ['Location'], kept: ['Role'] }, 'Removed: Location. Kept, because you changed them: Role.'],
  [{ removed: [], kept: [] }, "Nothing was removed: no saved detail came only from this lookup."],
])('takes a lookup back and says what happened %o', async (labels, sentence) => {
  const taken = attempt(1, { outcome: 'Taken back: you said this is another person' }, { taken_back_at: '2026-01-03T00:00:00Z' });
  const refused = attempt(2, { outcome: 'Nothing saved: you said this is another person', findings: [], citations: [] }, { state: 'suppressed' });
  const { calls, onAnnounce } = mount([page([attempt(1)]), { attempt_id: 1, ...labels }, page([refused, taken])]);
  await fireEvent.click(await screen.findByRole('button', { name: /^Actions for lookup of/ }));
  await fireEvent.click(await screen.findByRole('menuitem', { name: 'Not this person…' }));
  const dialog = within(screen.getByRole('dialog', { name: /^Take back the lookup of .*Jan/ }));
  expect(dialog.getByText(/a merge deletes lookups you haven't taken back/)).toBeDefined();
  await fireEvent.click(dialog.getByRole('button', { name: 'Take back lookup' }));
  expect(await screen.findByText(sentence)).toBeDefined();
  await waitFor(() => expect(onAnnounce.mock.calls).toEqual([[sentence]]));
  expect(calls[1]!.url).toContain('/research/attempts/1/take-back');
  expect(screen.queryByRole('dialog')).toBeNull();
  expect(screen.getByText('Nothing saved: you said this is another person')).toBeDefined();
  await fireEvent.click(screen.getByText('1 older lookup'));
  expect(screen.getByText('Taken back: you said this is another person')).toBeDefined();
  expect(screen.queryByRole('button', { name: /^Actions for/ })).toBeNull();
  await fireEvent.click(button('Details'));
  expect(screen.getByText('Example City')).toBeDefined();
});

it('asks for older lookups from the folded history', async () => {
  const attempts = Array.from({ length: 20 }, (_, index) => attempt(index + 1));
  const { calls } = mount([page(attempts), page([...attempts, attempt(21)])]);
  await fireEvent.click(await screen.findByText('19+ older lookups'));
  await fireEvent.click(button('Show older'));
  expect(await screen.findByText('20 older lookups')).toBeDefined();
  expect(calls[1]!.url).toContain('limit=40');
});

it.each([
  ['lookups off', page([], [], false), 'Web lookups are off.', true],
  ['no active provider', page([], []), "No lookup provider is ready. Check the provider's setup, then restart msgvault.", true],
  ['no consent', page([], [{ ...provider, consent: false, notice: 'Needs consent.' }]), 'Needs consent.', false],
])('says what to do with %s', async (_, answer, text, setup) => {
  const onSetUp = vi.fn();
  mount([answer], { onSetUp });
  expect(await screen.findByText(text, { exact: false })).toBeDefined();
  expect(unavailable('Look up')).toBe(true);
  expect(screen.getByText('No lookups yet')).toBeDefined();
  expect(screen.queryByRole('button', { name: 'Set up web lookups' }) !== null).toBe(setup);
  if (setup) {
    await fireEvent.click(button('Set up web lookups'));
    expect(onSetUp).toHaveBeenCalledOnce();
  }
});

it('offers each consented provider from a menu', async () => {
  const { calls } = mount([page([], [provider, { ...provider, name: 'Second', fingerprint: 'def', notice: "Today's request limit is used up." }]),
    Response.json({ run_id: 2 }, { status: 202 })]);
  expect(await screen.findByText("Second: Today's request limit is used up.")).toBeDefined();
  await fireEvent.click(button('Look up'));
  await fireEvent.click(await screen.findByRole('menuitem', { name: 'Second' }));
  await waitFor(() => expect(calls.length).toBeGreaterThan(1));
  expect(await calls[1]!.json()).toMatchObject({ profile_fingerprint: 'def' });
});

it('retries a failed first read', async () => {
  mount([Response.json({ message: 'Lookups are unavailable.' }, { status: 503 }), page()]);
  await fireEvent.click(await screen.findByRole('button', { name: 'Retry' }));
  expect(await screen.findByText('No lookups yet')).toBeDefined();
  expect(screen.queryByRole('alert')).toBeNull();
});
