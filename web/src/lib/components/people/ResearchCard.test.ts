import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';
import { createAPIClient } from '../../api/client';
import { requestOf } from '../../directory/entity-fixtures.test-support';
import type { DirectoryProfileController } from '../../directory/profile-controller.svelte';
import ResearchCard from './ResearchCard.svelte';

const provider = { name: 'exa-default', fingerprint: 'abc', consent: true, waiting: false };
const source = { id: 9, saved: false, canonical_url: 'https://directory.example.test/alex', title: 'Alex Example', publisher: 'Example Directory' };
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

it('shows a lookup waiting after start, then its result, and stops reading', async () => {
  vi.useFakeTimers();
  const waiting = page([], [{ ...provider, waiting: true, notice: 'Lookups wait because there is no API key for exa-default. Add one in Settings > People.' }]);
  const { calls, onChanged, onAnnounce } = mount([
    page(), Response.json({ run_id: 3 }, { status: 202 }),
    waiting, page([attempt(1)]),
  ]);
  await vi.advanceTimersByTimeAsync(0);
  expect(new URL(calls[0].url).searchParams.get('limit')).toBe('200');
  await fireEvent.click(button('Look up'));
  await vi.advanceTimersByTimeAsync(0);
  expect(onAnnounce.mock.calls).toEqual([['Lookup started.']]);
  expect(onChanged).not.toHaveBeenCalled();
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

it('stops both waiting spinners after five minutes until Retry', async () => {
  vi.useFakeTimers();
  const pending = attempt(1, { outcome: 'Waiting for the provider', findings: [], citations: [] }, { state: 'pending' });
  const waiting = { ...provider, waiting: true };
  mount([page([pending], [waiting, { ...waiting, name: 'Second', fingerprint: 'def' }])]);
  await vi.advanceTimersByTimeAsync(0);
  expect(document.querySelectorAll('.kit-spinner')).toHaveLength(2);
  await vi.advanceTimersByTimeAsync(300000);
  expect(screen.queryByText('Stopped checking for results.')).not.toBeNull();
  expect(document.querySelector('.kit-spinner')).toBeNull();
  await fireEvent.click(button('Retry'));
  await vi.advanceTimersByTimeAsync(0);
  expect(document.querySelectorAll('.kit-spinner')).toHaveLength(2);
  expect(screen.queryByText('Stopped checking for results.')).toBeNull();
});

it('shows an unfinished lookup and its reason even when another provider finished later', async () => {
  const notice = 'Lookups wait because there is no API key for exa-default.';
  const pending = attempt(1, { outcome: 'Waiting for the provider', findings: [], citations: [] }, { state: 'pending' });
  const waiting = { ...provider, waiting: true, notice };
  const { view } = mount([page([pending], [waiting])]);
  expect(await screen.findByText('Waiting for the provider')).toBeDefined();
  expect(screen.queryByText(/Waiting to start/)).toBeNull();
  expect(document.querySelector('.kit-spinner')).not.toBeNull();
  expect(screen.getByText(notice)).toBeDefined();
  view.unmount();

  mount([page([attempt(2, { provider: 'Second' }, { profile_fingerprint: 'def' }), pending], [waiting])]);
  expect(await screen.findByText('exa-default · Waiting for the provider')).toBeDefined();
});

it('suggests details only after a lookup that was sent', async () => {
  const unsent = attempt(1, { outcome: 'Not sent: needs a name and a current company', findings: [], citations: [] },
    { state: 'terminal', failure_class: 'missing_identity' });
  mount([page([unsent])], { onAddJob: vi.fn(), onAddWebsite: vi.fn() });
  expect(await screen.findByText('Not sent: needs a name and a current company')).toBeDefined();
  expect(screen.queryByText(/helps the next lookup/)).toBeNull();
  expect(screen.queryByRole('button', { name: /^Add (job|website)$/ })).toBeNull();
});

it('names the cited hosts, including one with a port no URL parser accepts', async () => {
  const odd = { ...source, id: 10, title: 'Another page', canonical_url: 'https://example.test:99999/page', publisher: '' };
  mount([page([attempt(1, { citations: [source, odd] })])]);
  expect(await screen.findByText('Example Directory · directory.example.test')).toBeDefined();
  const research = within(screen.getByRole('region', { name: 'Research' }));
  expect(research.getByRole('link', { name: 'Alex Example' }).getAttribute('href')).toBe(source.canonical_url);
  expect(screen.getByText('example.test:99999')).toBeDefined();
});

it('says once that nothing was saved, and per finding otherwise', async () => {
  const second = { ...finding, decision_key: 'd2', label: 'Role', value: 'Engineer', target_kind: 'employment', target_key: 'system:employment' };
  const { view } = mount([page([attempt(1, { findings: [finding, second] })])]);
  expect(await screen.findByText("Nothing was saved from this lookup. Details are saved only when other evidence, such as your mail, supports them.")).toBeDefined();
  expect(screen.getByText('Engineer')).toBeDefined();
  expect(screen.getAllByText('Source 1')).toHaveLength(2);
  view.unmount();

  mount([page([attempt(1, { findings: [finding, { ...second, action: 'applied', still_current: true }, { ...second, decision_key: 'd3', action: 'applied' }] })])]);
  expect(await screen.findByText('Not saved from this lookup · Source 1')).toBeDefined();
  expect(screen.getByText('Saved · Source 1')).toBeDefined();
  expect(screen.getByText('Saved at the time, updated since · Source 1')).toBeDefined();
  expect(screen.queryByText(/Nothing was saved from/)).toBeNull();
});

it('hides a value whose field did not load, until asked', async () => {
  mount([page([attempt(1)])], { profile: { ...profile, definitions: [] } });
  expect(await screen.findByText('Hidden')).toBeDefined();
  expect(screen.queryByText('Example City')).toBeNull();
  await fireEvent.click(button('Show Location'));
  expect(screen.getByText('Example City')).toBeDefined();
  await fireEvent.click(button('Hide Location'));
  expect(screen.queryByText('Example City')).toBeNull();
});

it.each([201, 409])('saves a cited page as a link, keeping focus on its row (%i)', async status => {
  const { view, calls, onAnnounce, onChanged } = mount([
    page([attempt(1)]), Response.json(status === 409 ? { error: 'contact_point_exists' } : {}, { status }),
    page([attempt(1, { citations: [{ ...source, saved: true }] })]), page([attempt(1)]),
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

  // Deleting the website reloads the same person's profile.
  await view.rerender({ refreshKey: {} });
  expect(await screen.findByRole('button', { name: 'Save as link: Alex Example' })).toBeDefined();
});

it('offers no link to save from a lookup that was taken back', async () => {
  const other = { ...source, id: 10, saved: true, canonical_url: 'https://example.test/alex', title: 'Alex elsewhere' };
  mount([page([attempt(1, { citations: [source, other] }, { taken_back_at: '2026-01-03T00:00:00Z' })])]);
  expect(await screen.findByRole('link', { name: 'Alex Example' })).toBeDefined();
  expect(screen.getAllByText('Saved as a link')).toHaveLength(1);
  expect(screen.queryByRole('button', { name: /^Save as link/ })).toBeNull();
  expect(screen.queryByText(/can start another paid one/)).toBeNull();
});

it('says when a provider lists no pages', async () => {
  mount([page([attempt(1, { citations: [], findings: [{ ...finding, citation_ids: [] }] })])]);
  expect(await screen.findByText("The provider didn't say which pages it used.")).toBeDefined();
});

it.each([
  ['there are no providers', []],
  ['no provider has consent', [{ ...provider, consent: false }]],
])('omits the paid lookup warning when %s', async (_, providers) => {
  mount([page([attempt(1)], providers)]);
  expect(await screen.findByRole('button', { name: /^Save as link/ })).toBeDefined();
  expect(screen.queryByText(/can start another paid one/)).toBeNull();
});

it('shows the server refusal once', async () => {
  mount([page(), Response.json({ message: 'A provider call is running' }, { status: 409 }), page()]);
  await fireEvent.click(await screen.findByRole('button', { name: 'Look up' }));
  expect((await screen.findByRole('alert')).textContent).toContain('A provider call is running.');
  expect(screen.getAllByRole('alert')).toHaveLength(1);
});

it('withdraws the tracking offer when the chosen provider loses consent', async () => {
  mount([page(), Response.json({ error: 'research_not_tracked' }, { status: 409 }),
    page([], [{ ...provider, consent: false }, { ...provider, name: 'Second', fingerprint: 'def', notice: 'Second ready.' }])]);
  await fireEvent.click(await screen.findByRole('button', { name: 'Look up' }));
  expect(await screen.findByText(/Second ready/)).toBeDefined();
  expect(screen.queryByRole('button', { name: 'Keep updated and look up' })).toBeNull();
});

it('offers to keep an untracked person updated, then starts the lookup', async () => {
  const { onAnnounce } = mount([
    page(), Response.json({ error: 'research_not_tracked' }, { status: 409 }), page(),
    { tracked: true }, Response.json({ run_id: 2 }, { status: 202 }), page([], [{ ...provider, waiting: true }]),
  ]);
  await fireEvent.click(await screen.findByRole('button', { name: 'Look up' }));
  expect(await screen.findByText(/looks up only people it keeps updated/)).toBeDefined();
  expect(screen.queryByRole('alert')).toBeNull();
  await fireEvent.click(button('Keep updated and look up'));
  expect(await screen.findByText('exa-default · Waiting to start')).toBeDefined();
  await waitFor(() => expect(onAnnounce.mock.calls).toEqual([['Lookup started.']]));
});

it.each([
  [{ removed: ['Location'], kept: ['Role'] }, 'Removed: Location. Kept, because you changed them: Role.'],
  [{ removed: [], kept: ['Role'] }, 'Nothing was removed. Kept, because you changed them: Role.'],
  [{ removed: [], kept: [] }, 'Nothing was removed.'],
])('takes a lookup back and says what happened %o', async (labels, sentence) => {
  const taken = attempt(1, { outcome: 'Taken back: you said this is another person' }, { taken_back_at: '2026-01-03T00:00:00Z' });
  const refused = attempt(2, { outcome: 'Nothing saved: you said this is another person', findings: [], citations: [] }, { state: 'suppressed', failure_class: 'owner_rejected' });
  const { calls, onAnnounce } = mount([page([attempt(1)]), { attempt_id: 1, ...labels }, page([refused, taken])]);
  await fireEvent.click(await screen.findByRole('button', { name: /^Actions for lookup of/ }));
  await fireEvent.click(await screen.findByRole('menuitem', { name: 'Not this person…' }));
  const dialog = within(screen.getByRole('dialog', { name: /^Take back the lookup of .*Jan/ }));
  expect(dialog.getByText(/Values you edited and links you saved stay\./)).toBeDefined();
  expect(dialog.getByText(/cost money, but msgvault may save nothing from them\./)).toBeDefined();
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
  expect(screen.queryByText('Not saved from this lookup · Source 1')).not.toBeNull();
  expect(screen.queryByText(/Details are saved only when/)).toBeNull();
});

it.each([
  ['lookups off', page([], [], false), 'Web lookups are off.'],
  ['no active provider', page([], []), "No lookup provider is ready. Check the provider's setup, then restart msgvault."],
  ['no consent', page([], [{ ...provider, consent: false, notice: 'Needs consent.' }]), 'No lookup provider has your consent.', 'Needs consent.'],
])('says what to do with %s', async (_, answer, text, notice?: string) => {
  const onSetUp = vi.fn();
  mount([answer], { onSetUp });
  expect(await screen.findByText(text)).toBeDefined();
  if (notice) expect(screen.getByText(notice)).toBeDefined();
  expect(unavailable('Look up')).toBe(true);
  expect(screen.getByText('No lookups yet')).toBeDefined();
  await fireEvent.click(button('Set up web lookups'));
  expect(onSetUp).toHaveBeenCalledOnce();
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
