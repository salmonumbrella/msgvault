import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import NoteEntryList from './NoteEntryList.svelte';
import { entry, fakeClient } from './fixtures.test-support';

const LIST = '/api/v1/people/7/entries';
const headings = () => screen.queryAllByRole('heading', { level: 4 }).map((heading) => heading.textContent);

describe('NoteEntryList', () => {
  // A Thursday.
  beforeEach(() => vi.useFakeTimers({ toFake: ['Date'], now: new Date(2026, 9, 15, 12) }));
  afterEach(() => vi.useRealTimers());

  it('groups this week, then months newest first, and shows more', async () => {
    const pages = [
      [entry(4, { local_date: '2026-10-12' }), entry(3, { local_date: '2026-10-11' })],
      [entry(2, { local_date: '2026-09-30' }), entry(1, { local_date: '2026-09-01' })],
    ];
    const { client, calls } = fakeClient((call) => Response.json({ entries: pages[call.query.offset ? 1 : 0], total_count: 4, people: [] }));
    render(NoteEntryList, { client, personID: 7 });

    await screen.findByText('Entry 4');
    expect(headings()).toEqual(['This week', 'October 2026']);
    await fireEvent.click(screen.getByRole('button', { name: 'Show more' }));

    await screen.findByText('Entry 1');
    expect(headings()).toEqual(['This week', 'October 2026', 'September 2026']);
    expect(screen.queryByRole('button', { name: 'Show more' })).toBeNull();
    expect(calls.at(-1)).toMatchObject({ path: LIST, query: { offset: '2' } });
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
