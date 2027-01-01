import { todayStr } from '@kenn-io/kit-ui';
import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { describe, expect, it, vi } from 'vitest';

import { textDraft } from '../../drafts';
import NoteComposer from './NoteComposer.svelte';
import { entry, fakeClient, type Call } from './fixtures.test-support';

const ENTRIES = /^\/api\/v1\/days\/[\d-]+\/entries$/;
const REMINDERS = '/api/v1/people/7/reminders';

function reminder(): Response {
  return Response.json({ id: 3, person_id: 7, title: 'Send the deck', due_date: '2026-10-20' }, { status: 201 });
}

/** Answers notes and follow-ups; `fail` overrides an answer. */
function answers(fail: (call: Call) => Response | Promise<Response> | undefined = () => undefined) {
  return fakeClient((call) => fail(call)
    ?? (ENTRIES.test(call.path) ? Response.json(entry(41), { status: 201 }) : undefined)
    ?? (call.path === REMINDERS ? reminder() : undefined));
}

const note = () => screen.getByRole<HTMLTextAreaElement>('textbox', { name: 'Note' });
const followUp = () => screen.getByRole<HTMLInputElement>('textbox', { name: 'Follow-up' });
const type = (field: HTMLElement, value: string) => fireEvent.input(field, { target: { value } });
const save = () => fireEvent.click(screen.getByRole('button', { name: 'Save note' }));
const writes = (calls: Call[]) => calls.filter((call) => call.method === 'POST' && !call.query.dry_run);

describe('NoteComposer', () => {
  it('saves a note with a follow-up', async () => {
    const { client, calls } = answers();
    const onSaved = vi.fn();
    const onAnnounce = vi.fn();
    render(NoteComposer, { client, personID: 7, onSaved, onAnnounce });

    await type(note(), 'Talked about the deck');
    await fireEvent.click(screen.getByRole('radio', { name: 'Call' }));
    await type(followUp(), 'Send the deck next Tuesday');
    expect(await screen.findByText(/Tuesday, Oct 20/)).toBeDefined();
    await save();

    await waitFor(() => expect(onAnnounce).toHaveBeenCalledWith(expect.stringMatching(/^Follow-up set for Tuesday, Oct 20/)));
    expect(writes(calls).map((call) => call.body)).toEqual([
      { body: 'Talked about the deck', kind: 'call', person_ids: [7] },
      { text: 'Send the deck next Tuesday', today: todayStr(), source_entry_id: 41 },
    ]);
    expect(calls.find((call) => call.query.dry_run)?.body).toEqual({ text: 'Send the deck next Tuesday', today: todayStr() });
    expect(note().value).toBe('');
    expect(followUp().value).toBe('');
    expect(onSaved).toHaveBeenCalledOnce();
  });

  it('saves a follow-up alone without creating an entry', async () => {
    const { client, calls } = answers();
    const onSaved = vi.fn();
    render(NoteComposer, { client, personID: 7, onSaved });

    await type(followUp(), 'Call Friday');
    await save();

    await waitFor(() => expect(followUp().value).toBe(''));
    expect(writes(calls).map((call) => [call.path, call.body])).toEqual([[REMINDERS, { text: 'Call Friday', today: todayStr() }]]);
    expect(onSaved).not.toHaveBeenCalled();
  });

  it('writes nothing for an undated follow-up and focuses it', async () => {
    const { client, calls } = answers((call) => call.path === REMINDERS
      ? Response.json({ error: 'reminder_date_missing', message: 'No clear date.' }, { status: 422 }) : undefined);
    render(NoteComposer, { client, personID: 7 });

    await type(note(), 'Talked about the deck');
    await type(followUp(), 'Send the deck');
    await save();

    expect(await screen.findByText('Add a date to the follow-up, such as "Friday".')).toBeDefined();
    await waitFor(() => expect(document.activeElement).toBe(followUp()));
    expect(writes(calls)).toEqual([]);
    expect(note().value).toBe('Talked about the deck');
  });

  it('keeps the follow-up line when the reminder request fails, then sends only the reminder', async () => {
    let failing = true;
    const { client, calls } = answers((call) => failing && call.path === REMINDERS && !call.query.dry_run
      ? Response.json({ error: 'internal_error', message: 'disk full' }, { status: 500 }) : undefined);
    render(NoteComposer, { client, personID: 7 });

    await type(note(), 'Talked about the deck');
    await type(followUp(), 'Send the deck next Tuesday');
    await save();

    expect(await screen.findByText("Couldn't save the follow-up")).toBeDefined();
    expect(note().value).toBe('');
    expect(followUp().value).toBe('Send the deck next Tuesday');

    failing = false;
    calls.length = 0;
    await save();
    await waitFor(() => expect(followUp().value).toBe(''));
    expect(writes(calls).map((call) => [call.path, call.body])).toEqual([
      [REMINDERS, { text: 'Send the deck next Tuesday', today: todayStr(), source_entry_id: 41 }],
    ]);
  });

  it('names the note too when the date check fails', async () => {
    const { client, calls } = answers((call) => call.query.dry_run
      ? Response.json({ error: 'internal_error', message: 'disk full' }, { status: 500 }) : undefined);
    render(NoteComposer, { client, personID: 7 });

    await type(note(), 'Talked about the deck');
    await type(followUp(), 'Call Friday');
    await save();

    expect(await screen.findByText("Couldn't save the note or the follow-up")).toBeDefined();
    expect(writes(calls)).toEqual([]);
  });

  it('keeps the text when the note cannot be saved, and asks for something to save', async () => {
    const { client } = fakeClient(() => undefined);
    render(NoteComposer, { client, personID: 7 });

    await save();
    expect(await screen.findByText('Write a note or a follow-up.')).toBeDefined();
    await type(note(), 'Talked about the deck');
    await save();
    expect(await screen.findByText("Couldn't save the note")).toBeDefined();
    expect(note().value).toBe('Talked about the deck');
  });

  it('inserts a mention token for a person other than this one', async () => {
    const { client, calls } = fakeClient((call) => call.path === '/api/v1/people/directory'
      ? Response.json({ people: [{ id: 7, display_name: 'Alex Vale' }, { id: 12, display_name: 'Rowan Vale' }] }) : undefined);
    render(NoteComposer, { client, personID: 7 });

    await type(note(), '@vale');
    const option = await screen.findByRole('option', { name: 'Rowan Vale' });
    expect(screen.getAllByRole('option')).toHaveLength(1);
    await fireEvent.mouseDown(option);

    await waitFor(() => expect(note().value).toBe('@[Rowan Vale](person:12) '));
    expect(calls.at(-1)?.query.q).toBe('vale');
  });

  it('saves on Cmd+Enter', async () => {
    const { client, calls } = answers();
    render(NoteComposer, { client, personID: 7 });

    await type(note(), 'Talked about the deck');
    await fireEvent.keyDown(note(), { key: 'Enter', metaKey: true });

    await waitFor(() => expect(writes(calls)).toHaveLength(1));
  });

  it('keeps a draft across a remount and clears it after a save', async () => {
    const { client, calls } = answers();
    const first = render(NoteComposer, { client, personID: 7 });
    await type(note(), 'Unsent words');
    await type(followUp(), 'Call Friday');
    await fireEvent.click(screen.getByRole('radio', { name: 'Meeting' }));
    first.unmount();
    textDraft('note', '7', 'date').write('2026-01-05');

    const second = render(NoteComposer, { client, personID: 7 });
    expect(note().value).toBe('Unsent words');
    expect(followUp().value).toBe('Call Friday');
    expect(screen.getByRole('radio', { name: 'Meeting' }).getAttribute('aria-checked')).toBe('true');
    await save();

    await waitFor(() => expect(note().value).toBe(''));
    await waitFor(() => expect(textDraft('note', '7', 'follow-up').read()).toBe(''));
    expect(textDraft('note', '7', 'body').read()).toBe('');
    expect(textDraft('note', '7', 'kind').read()).toBe('');
    expect(writes(calls)[0]?.path).toBe('/api/v1/days/2026-01-05/entries');
    second.unmount();

    // A date left without note text is not restored.
    textDraft('note', '7', 'date').write('2026-01-05');
    render(NoteComposer, { client, personID: 7 });
    calls.length = 0;
    await type(note(), 'Later words');
    await save();
    await waitFor(() => expect(writes(calls)[0]?.path).toBe(`/api/v1/days/${todayStr()}/entries`));
  });

  it('keeps a newer draft when a save started before leaving finishes', async () => {
    let release!: (response: Response) => void;
    const held = new Promise<Response>((resolve) => release = resolve);
    const { client, calls } = answers((call) => ENTRIES.test(call.path) ? held : undefined);
    const onAnnounce = vi.fn();
    const first = render(NoteComposer, { client, personID: 7, onAnnounce });
    await type(note(), 'Talked about the deck');
    await type(followUp(), 'Call Friday');
    await save();
    await waitFor(() => expect(writes(calls)).toHaveLength(1));
    first.unmount();

    render(NoteComposer, { client, personID: 7 });
    await type(note(), 'A newer thought');
    await type(followUp(), 'Email Monday');
    release(Response.json(entry(41), { status: 201 }));

    await waitFor(() => expect(onAnnounce).toHaveBeenCalled());
    expect(textDraft('note', '7', 'body').read()).toBe('A newer thought');
    expect(textDraft('note', '7', 'follow-up').read()).toBe('Email Monday');
  });
});
