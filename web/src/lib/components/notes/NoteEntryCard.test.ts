import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { describe, expect, it, vi } from 'vitest';

import NoteEntryCard from './NoteEntryCard.svelte';
import { entry, fakeClient } from './fixtures.test-support';

const people = [{ id: 7, display_name: 'Rowan Vale' }, { id: 8, display_name: 'Alex Example' }];

async function choose(item: string): Promise<void> {
  await fireEvent.click(screen.getByRole('button', { name: /^Actions for / }));
  await fireEvent.click(await screen.findByRole('menuitem', { name: item }));
}

describe('NoteEntryCard', () => {
  it('names whose page a mentioning entry was written on and opens people', async () => {
    const onOpenPerson = vi.fn();
    const props = { client: fakeClient(() => undefined).client, personID: 7, onOpenPerson, onChanged: vi.fn() };
    const view = render(NoteEntryCard, {
      ...props, people,
      // Person 9 was merged away or deleted, so that mention is no longer a target.
      entry: entry(1, { body: 'Met @[Rowan Vale](person:7) and @[Gone Person](person:9)', person_ids: [7, 8] }),
    });

    await fireEvent.click(screen.getByRole('button', { name: 'via Alex Example' }));
    await fireEvent.click(screen.getByRole('button', { name: '@Rowan Vale' }));
    expect(onOpenPerson.mock.calls).toEqual([[8], [7]]);
    expect(screen.queryByRole('button', { name: '@Gone Person' })).toBeNull();
    expect(screen.getByText(/@Gone Person/)).toBeDefined();

    // Only a single unmentioned target identifies the page.
    const body = 'Met @[Rowan Vale](person:7)';
    await view.rerender({ ...props, people, entry: entry(1, { body, person_ids: [7, 8, 9] }) });
    expect(screen.queryByRole('button', { name: /^via / })).toBeNull();

    await view.rerender({ ...props, people: [], entry: entry(2, { body, person_ids: [7, 8] }) });
    expect(screen.getByRole('button', { name: 'via Person 8' })).toBeDefined();
  });

  it.each([
    // The removed mention leaves that person's page; the person written on stays.
    { body: 'Met @[Rowan Vale](person:12)', targets: [7, 12], sent: [7] },
    // Every target was mentioned, so the note stays on this page.
    { body: '@[Rowan Vale](person:7) and @[Alex Example](person:8)', targets: [7, 8], sent: [7] },
  ])('sends the people an edit keeps: $targets', async ({ body, targets, sent }) => {
    const { client, calls } = fakeClient(() => Response.json(entry(1)));
    const onChanged = vi.fn();
    render(NoteEntryCard, { client, personID: 7, onChanged, entry: entry(1, { body, person_ids: targets, kind: 'call' }) });

    await choose('Edit');
    await fireEvent.input(await screen.findByRole('textbox', { name: 'Note' }), { target: { value: 'Rewritten' } });
    await fireEvent.click(screen.getByRole('radio', { name: 'Email' }));
    await fireEvent.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(onChanged).toHaveBeenCalledOnce());
    expect(calls).toEqual([expect.objectContaining({
      method: 'PATCH', path: '/api/v1/days/entries/1', body: { body: 'Rewritten', kind: 'email', person_ids: sent },
    })]);
    expect(screen.queryByRole('dialog')).toBeNull();
  });

  it.each([
    { change: 'the kind', text: undefined, kind: 'Email', sent: [{ kind: 'email' }] },
    { change: 'the text', text: 'Rewritten', kind: undefined, sent: [{ body: 'Rewritten' }] },
    { change: 'nothing', text: 'Entry 1 ', kind: undefined, sent: [] },
  ])('sends only what an edit changed: $change', async ({ text, kind, sent }) => {
    const { client, calls } = fakeClient(() => Response.json(entry(1)));
    const props = { client, personID: 7, onChanged: vi.fn(), entry: entry(1) };
    const view = render(NoteEntryCard, props);

    await choose('Edit');
    const field = await screen.findByRole('textbox', { name: 'Note' });
    // Another edit of the note arrives while the dialog is open.
    await view.rerender({ ...props, entry: entry(1, { body: 'Met @[Alex Example](person:8)', kind: 'call', person_ids: [7, 8] }) });
    if (text) await fireEvent.input(field, { target: { value: text } });
    if (kind) await fireEvent.click(screen.getByRole('radio', { name: kind }));
    await fireEvent.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(calls.map((call) => call.body)).toEqual(sent);
  });

  it.each(['metaKey', 'ctrlKey'])('saves an edit on %s+Enter, unless the note is empty', async (modifier) => {
    const { client, calls } = fakeClient(() => Response.json(entry(1)));
    const onChanged = vi.fn();
    render(NoteEntryCard, { client, personID: 7, onChanged, entry: entry(1) });

    await choose('Edit');
    const field = await screen.findByRole('textbox', { name: 'Note' });
    await fireEvent.input(field, { target: { value: ' ' } });
    await fireEvent.keyDown(field, { key: 'Enter', [modifier]: true });
    await fireEvent.input(field, { target: { value: 'Rewritten' } });
    await fireEvent.keyDown(field, { key: 'Enter', [modifier]: true });

    await waitFor(() => expect(onChanged).toHaveBeenCalledOnce());
    expect(calls).toEqual([expect.objectContaining({ method: 'PATCH', body: expect.objectContaining({ body: 'Rewritten' }) })]);
  });

  it('keeps the dialog open when an edit fails', async () => {
    const onChanged = vi.fn();
    render(NoteEntryCard, { client: fakeClient(() => undefined).client, personID: 7, onChanged, entry: entry(1) });

    await choose('Edit');
    await fireEvent.input(await screen.findByRole('textbox', { name: 'Note' }), { target: { value: 'Rewritten' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Save' }));

    expect(await screen.findByText("Couldn't save the changes")).toBeDefined();
    expect(screen.getByRole('dialog')).toBeDefined();
    expect(onChanged).not.toHaveBeenCalled();
  });

  it('shows an image and a document link, and removes a file after asking', async () => {
    const { client, calls } = fakeClient(() => new Response(null, { status: 204 }));
    const onChanged = vi.fn();
    const file = (id: number, filename: string, mime_type: string) => ({ id, entry_id: 1, filename, mime_type, size_bytes: 2048, created_at: '2026-10-13T10:00:00Z' });
    render(NoteEntryCard, {
      client, personID: 7, onChanged,
      entry: entry(1, { files: [file(5, 'whiteboard.png', 'image/png'), file(6, 'plan.pdf', 'application/pdf')] }),
    });

    expect(screen.getByRole('img', { name: 'whiteboard.png' }).getAttribute('src')).toBe('/api/v1/days/entries/files/5/content');
    const link = screen.getByRole('link', { name: 'plan.pdf' });
    expect([link.getAttribute('href'), link.getAttribute('download')]).toEqual(['/api/v1/days/entries/files/6/content', 'plan.pdf']);
    expect(screen.getByText('2 KB')).toBeDefined();

    await fireEvent.click(screen.getByRole('button', { name: 'Remove plan.pdf' }));
    expect(await screen.findByRole('dialog', { name: 'Remove this file?' })).toBeDefined();
    expect(screen.getByText(/^plan\.pdf is removed/)).toBeDefined();
    expect(calls).toEqual([]);
    await fireEvent.click(screen.getByRole('button', { name: 'Remove file' }));
    await waitFor(() => expect(onChanged).toHaveBeenCalledOnce());
    expect(calls).toMatchObject([{ method: 'DELETE', path: '/api/v1/days/entries/files/6' }]);
  });

  it('deletes after confirmation, and reports a failure', async () => {
    let failing = true;
    const { client, calls } = fakeClient(() => failing ? undefined : new Response(null, { status: 204 }));
    const onChanged = vi.fn();
    render(NoteEntryCard, { client, personID: 7, onChanged, entry: entry(1) });

    await choose('Delete');
    expect(await screen.findByRole('dialog', { name: 'Delete this note?' })).toBeDefined();
    expect(calls).toEqual([]);
    await fireEvent.click(screen.getByRole('button', { name: 'Delete note' }));
    expect(await screen.findByText("Couldn't delete the note. unexpected request")).toBeDefined();

    failing = false;
    await fireEvent.click(screen.getByRole('button', { name: 'Delete note' }));
    await waitFor(() => expect(onChanged).toHaveBeenCalledOnce());
    expect(calls.at(-1)).toMatchObject({ method: 'DELETE', path: '/api/v1/days/entries/1' });
    expect(screen.queryByRole('dialog')).toBeNull();
  });
});
