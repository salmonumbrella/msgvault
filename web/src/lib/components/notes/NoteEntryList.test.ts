import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import NoteEntryList from './NoteEntryList.svelte';
import { entry, fakeClient } from './fixtures.test-support';

const headings = () => screen.queryAllByRole('heading', { level: 4 }).map((heading) => heading.textContent);

describe('NoteEntryList', () => {
  // A Thursday.
  beforeEach(() => vi.useFakeTimers({ toFake: ['Date'], now: new Date(2026, 9, 15, 12) }));
  afterEach(() => vi.useRealTimers());

  it('groups this week, then months newest first', async () => {
    const all = [
      entry(4, { local_date: '2026-10-12' }), entry(3, { local_date: '2026-10-11' }),
      entry(2, { local_date: '2026-09-30' }), entry(1, { local_date: '2026-09-01' }),
    ];
    const { client } = fakeClient(() => Response.json({ entries: all, total_count: all.length, people: [] }));
    render(NoteEntryList, { client, personID: 7 });

    await screen.findByText('Entry 1');
    expect(headings()).toEqual(['This week', 'October 2026', 'September 2026']);
  });

  it.each([
    { count: 21, first: 20 },
    { count: 501, first: 500 },
  ])('shows more of $count notes when one is added elsewhere first', async ({ count, first }) => {
    const all = Array.from({ length: count }, (_, index) => entry(count - index));
    let shown = first;
    const { client } = fakeClient(({ query }) => {
      const offset = Number(query.offset ?? 0);
      // The first answer is long, so that one Show more reaches past the cap.
      const limit = shown || Number(query.limit);
      shown = 0;
      return Response.json({ entries: all.slice(offset, offset + limit), total_count: all.length, people: [] });
    });
    const { container } = render(NoteEntryList, { client, personID: 7 });
    await screen.findByRole('button', { name: 'Show more' });

    all.unshift(entry(count + 1));
    await fireEvent.click(screen.getByRole('button', { name: 'Show more' }));

    const bodies = () => [...container.querySelectorAll('.body')].map((body) => body.textContent);
    await waitFor(() => expect(bodies()).toContain('Entry 1'));
    // A window past the cap starts where the new note pushed it, and keeps the rows before it.
    const ids = count > 500 ? all.slice(1) : all;
    expect(bodies()).toEqual(ids.map((item) => item.body));
    if (count <= 500) expect(screen.queryByRole('button', { name: 'Show more' })).toBeNull();
  });

  it('retries a failed load and reloads after a save', async () => {
    let failing = true;
    let saved = false;
    const { client } = fakeClient((call) => {
      if (call.method === 'POST') { saved = true; return Response.json(entry(2), { status: 201 }); }
      if (failing) return undefined;
      return Response.json({ entries: saved ? [entry(2)] : [], total_count: saved ? 1 : 0, people: [] });
    });
    render(NoteEntryList, { client, personID: 7 });

    expect(await screen.findByText("Couldn't load dated notes")).toBeDefined();
    expect(screen.queryByText('No dated notes yet')).toBeNull();
    failing = false;
    await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    expect(await screen.findByText('No dated notes yet')).toBeDefined();

    await fireEvent.input(screen.getByRole('textbox', { name: 'Note' }), { target: { value: 'Entry 2' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Save note' }));
    await waitFor(() => expect(headings()).toEqual(['This week']));
    expect(screen.queryByText('No dated notes yet')).toBeNull();
  });

  it('keeps reviewing a note when it leaves the list and refreshes after saving', async () => {
    const item = { id: 1, decision: 'pending', proposal: { kind: 'category', value: 'Wine', quote: 'wine', quote_start: 0, quote_end: 4 } };
    const capture = { id: 5, person_id: 7, entry_id: 2, status: 'proposed', dropped_count: 0, created_at: '2026-10-13T10:00:00Z', items: [item] };
    let visibleID = 2;
    const { client, calls } = fakeClient((call) => {
      if (call.path === '/api/v1/people/7/note-captures') return Response.json({ captures: [capture] });
      if (call.method === 'POST') return Response.json({ ...capture, status: 'reviewed', items: [{ ...item, decision: 'accepted', outcome: 'saved' }] });
      return Response.json({ entries: [entry(visibleID)], total_count: 1, people: [] });
    });
    const onProfileChanged = vi.fn();
    const view = render(NoteEntryList, { client, personID: 7, refreshKey: '1', onProfileChanged });
    await fireEvent.click(await screen.findByRole('button', { name: /^Actions for note from/ }));
    await fireEvent.click(await screen.findByRole('menuitem', { name: 'Capture details' }));
    visibleID = 3;
    await view.rerender({ client, personID: 7, refreshKey: '2', onProfileChanged });
    await screen.findByText('Entry 3');
    const reads = () => calls.filter((call) => call.path === '/api/v1/people/7/entries').length;

    const save = await screen.findByRole('button', { name: 'Save selected (1)' });
    const before = reads();
    await fireEvent.click(save);

    await waitFor(() => expect(onProfileChanged).toHaveBeenCalledOnce());
    await waitFor(() => expect(reads()).toBe(before + 1));
  });

  it('reloads for a new refreshKey and keeps the composer text', async () => {
    let newest = 1;
    const { client } = fakeClient(() => Response.json({ entries: [entry(newest)], total_count: 1, people: [] }));
    const view = render(NoteEntryList, { client, personID: 7, refreshKey: '1' });
    await screen.findByText('Entry 1');
    await fireEvent.input(screen.getByRole('textbox', { name: 'Note' }), { target: { value: 'Unsent words' } });

    newest = 2;
    await view.rerender({ client, personID: 7, refreshKey: '2' });

    await screen.findByText('Entry 2');
    expect(screen.getByRole<HTMLTextAreaElement>('textbox', { name: 'Note' }).value).toBe('Unsent words');
  });

  it('keeps an open edit when a save adds a heading above it', async () => {
    let release!: () => void;
    const held = new Promise<void>((resolve) => release = resolve);
    let saved = false;
    const old = entry(1, { local_date: '2026-09-01' });
    const { client } = fakeClient((call) => {
      if (call.method === 'POST') return held.then(() => { saved = true; return Response.json(entry(2), { status: 201 }); });
      const entries = saved ? [entry(2), old] : [old];
      return Response.json({ entries, total_count: entries.length, people: [] });
    });
    render(NoteEntryList, { client, personID: 7 });
    await screen.findByText('Entry 1');
    await fireEvent.input(screen.getByRole('textbox', { name: 'Note' }), { target: { value: 'Entry 2' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Save note' }));
    await fireEvent.click(screen.getByRole('button', { name: /^Actions for note from/ }));
    await fireEvent.click(await screen.findByRole('menuitem', { name: 'Edit' }));
    const field = () => within(screen.getByRole('dialog', { name: 'Edit note' })).getByRole<HTMLTextAreaElement>('textbox', { name: 'Note' });
    await fireEvent.input(field(), { target: { value: 'Unsent edit' } });

    release();

    await waitFor(() => expect(headings()).toEqual(['This week', 'September 2026']));
    expect(field().value).toBe('Unsent edit');
  });

  it('shows the note of a save that ends after it is mounted', async () => {
    let release!: () => void;
    const held = new Promise<void>((resolve) => release = resolve);
    let saved = false;
    const { client } = fakeClient((call) => {
      if (call.method === 'POST') return held.then(() => { saved = true; return Response.json(entry(2), { status: 201 }); });
      return Response.json({ entries: saved ? [entry(2)] : [], total_count: saved ? 1 : 0, people: [] });
    });
    const first = render(NoteEntryList, { client, personID: 7 });
    await screen.findByText('No dated notes yet');
    await fireEvent.input(screen.getByRole('textbox', { name: 'Note' }), { target: { value: 'Entry 2' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Save note' }));
    first.unmount();

    render(NoteEntryList, { client, personID: 7 });
    release();

    await waitFor(() => expect(headings()).toEqual(['This week']));
  });
});
