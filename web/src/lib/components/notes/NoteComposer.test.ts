import { todayStr } from '@kenn-io/kit-ui';
import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { textDraft } from '../../drafts';
import NoteComposer, { waitingFiles } from './NoteComposer.svelte';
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
const paths = (calls: Call[]) => writes(calls).map((call) => call.path);
const FILES = '/api/v1/days/entries/41/files';
const image = new File(['png'], 'whiteboard.png', { type: 'image/png' });
const pdf = new File(['pdf'], 'plan.pdf', { type: 'application/pdf' });
const attach = (...files: File[]) => fireEvent.drop(screen.getByRole('group', { name: 'New note' }), { dataTransfer: { types: ['Files'], files } });
const paste = (files: File[], text = '') => fireEvent.paste(note(), { clipboardData: { files, getData: () => text } });
const attached = (file: File) => Response.json({ id: 5, entry_id: 41, filename: file.name }, { status: 201 });

describe('NoteComposer', () => {
  // Waiting files live as long as the module.
  afterEach(() => { for (const id of Object.keys(waitingFiles)) delete waitingFiles[Number(id)]; });

  it('uploads a pasted image after saving a note for it', async () => {
    const append = vi.spyOn(FormData.prototype, 'append');
    const { client, calls } = answers((call) => call.path === FILES ? attached(image) : undefined);
    render(NoteComposer, { client, personID: 7 });

    // A spreadsheet copies a picture of its cells too, which must not be attached.
    await paste([new File(['png'], 'image.png')], 'Q1\t40');
    expect(screen.queryByRole('list', { name: 'Files to attach' })).toBeNull();
    await paste([image]);
    expect(screen.getByRole('list', { name: 'Files to attach' }).textContent).toContain('whiteboard.png');
    expect(calls).toEqual([]);
    await save();

    await waitFor(() => expect(screen.queryByRole('list', { name: 'Files to attach' })).toBeNull());
    expect(paths(calls)).toEqual([`/api/v1/days/${todayStr()}/entries`, FILES]);
    expect(calls[0]?.body).toMatchObject({ body: 'Attached files' });
    expect(append).toHaveBeenCalledWith('file', image);
  });

  it('refuses a large file or an unknown type before any request', async () => {
    const { client, calls } = answers();
    render(NoteComposer, { client, personID: 7 });
    const large = new File(['x'], 'scan.pdf');
    Object.defineProperty(large, 'size', { value: 60 << 20 });

    await attach(large);
    expect(screen.getByText('Files must be 50 MB or smaller.')).toBeDefined();
    await attach(new File(['x'], 'page.html'));
    expect(screen.getByText('Only PDF, PNG, JPEG, GIF, WebP, text, Markdown and CSV files can be attached.')).toBeDefined();
    expect(screen.queryByRole('list', { name: 'Files to attach' })).toBeNull();
    expect(calls).toEqual([]);
  });

  it('keeps the files and uploads nothing when the note cannot be saved', async () => {
    const { client, calls } = fakeClient(() => undefined);
    render(NoteComposer, { client, personID: 7 });
    await type(note(), 'Talked about the deck');
    await attach(pdf);
    await save();

    expect(await screen.findByText("Couldn't save the note")).toBeDefined();
    expect(paths(calls)).toEqual([`/api/v1/days/${todayStr()}/entries`]);
    expect(screen.getByRole('button', { name: 'Remove plan.pdf' })).toBeDefined();
  });

  it('retries a failed file on its own note, across a remount, and keeps it off the next note', async () => {
    let failing = true;
    const { client, calls } = answers((call) => {
      if (call.path === REMINDERS && !call.query.dry_run) return Response.json({ id: 3, due_date: '2026-10-20', source_entry_id: 41 }, { status: 201 });
      if (call.path !== FILES) return undefined;
      return failing ? Response.json({ error: 'internal_error', message: 'disk full' }, { status: 500 }) : attached(pdf);
    });
    const first = render(NoteComposer, { client, personID: 7 });
    await attach(pdf);
    await type(followUp(), 'Call Friday');
    await save();

    expect(await screen.findByText("Couldn't attach plan.pdf")).toBeDefined();
    expect(screen.getByText('disk full')).toBeDefined();
    expect(writes(calls)[0]?.body).toMatchObject({ source_entry: { body: 'Attached files' } });
    first.unmount();
    render(NoteComposer, { client, personID: 7 });
    calls.length = 0;
    await type(note(), 'Later words');
    await save();
    await waitFor(() => expect(note().value).toBe(''));
    expect(paths(calls)).toEqual([`/api/v1/days/${todayStr()}/entries`]);

    failing = false;
    calls.length = 0;
    await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await waitFor(() => expect(screen.queryByRole('list', { name: 'Files to attach' })).toBeNull());
    expect(paths(calls)).toEqual([FILES]);
  });

  it('disables a composer mounted during a save, then empties it', async () => {
    let release!: (response: Response) => void;
    const held = new Promise<Response>((resolve) => release = resolve);
    const { client, calls } = answers((call) => ENTRIES.test(call.path) ? held : undefined);
    const first = render(NoteComposer, { client, personID: 7 });
    await type(note(), 'Talked about the deck');
    await save();
    await waitFor(() => expect(writes(calls)).toHaveLength(1));
    // A reload now would still find the words.
    expect(textDraft('note', '7', 'body').read()).toBe('Talked about the deck');
    first.unmount();

    render(NoteComposer, { client, personID: 7 });
    expect(note().disabled).toBe(true);
    expect(followUp().disabled).toBe(true);
    await fireEvent.keyDown(note(), { key: 'Enter', metaKey: true });
    // Files are ignored, and the browser still must not open a dropped one.
    expect(await attach(pdf)).toBe(false);
    await paste([image]);
    expect(screen.queryByRole('list', { name: 'Files to attach' })).toBeNull();
    release(Response.json(entry(41), { status: 201 }));

    await waitFor(() => expect(note().value).toBe(''));
    expect(note().disabled).toBe(false);
    expect(writes(calls)).toHaveLength(1);
  });

  it('keeps both lines when a save fails, and sends them again in one request', async () => {
    let failing = true;
    const { client, calls } = answers((call) => failing && call.path === REMINDERS && !call.query.dry_run
      ? Response.json({ error: 'internal_error', message: 'disk full' }, { status: 500 }) : undefined);
    render(NoteComposer, { client, personID: 7 });

    await type(note(), 'Talked about the deck');
    await type(followUp(), 'Send the deck next Tuesday');
    await save();

    expect(await screen.findByText("Couldn't save the note or the follow-up")).toBeDefined();
    expect(note().value).toBe('Talked about the deck');
    expect(followUp().value).toBe('Send the deck next Tuesday');
    expect(textDraft('note', '7', 'body').read()).toBe('Talked about the deck');
    expect(textDraft('note', '7', 'follow-up').read()).toBe('Send the deck next Tuesday');

    failing = false;
    calls.length = 0;
    await save();
    await waitFor(() => expect(followUp().value).toBe(''));
    expect(writes(calls).map((call) => [call.path, call.body])).toEqual([[REMINDERS, {
      text: 'Send the deck next Tuesday', today: todayStr(),
      source_entry: { date: todayStr(), kind: 'note', body: 'Talked about the deck' },
    }]]);
  });

  it('saves a note with a follow-up in one write', async () => {
    const { client, calls } = answers();
    const onAnnounce = vi.fn();
    render(NoteComposer, { client, personID: 7, onAnnounce });

    await type(note(), 'Talked about the deck');
    await fireEvent.click(screen.getByRole('radio', { name: 'Call' }));
    await type(followUp(), 'Send the deck next Tuesday');
    expect(await screen.findByText(/Tuesday, Oct 20/)).toBeDefined();
    // The old date goes as soon as the line changes.
    await type(followUp(), 'Send the deck next Tuesday morning');
    expect(screen.queryByText(/Tuesday, Oct 20/)).toBeNull();
    await save();

    await waitFor(() => expect(onAnnounce).toHaveBeenCalledWith(expect.stringMatching(/^Follow-up set for Tuesday, Oct 20/)));
    expect(writes(calls).map((call) => [call.path, call.body])).toEqual([[REMINDERS, {
      text: 'Send the deck next Tuesday morning', today: todayStr(),
      source_entry: { date: todayStr(), kind: 'call', body: 'Talked about the deck' },
    }]]);
    expect(calls.find((call) => call.query.dry_run)?.body).toEqual({ text: 'Send the deck next Tuesday', today: todayStr() });
    expect(note().value).toBe('');
    expect(followUp().value).toBe('');
  });

  it('saves a follow-up alone without creating an entry', async () => {
    const { client, calls } = answers();
    render(NoteComposer, { client, personID: 7 });

    await type(followUp(), 'Call Friday');
    await save();

    await waitFor(() => expect(followUp().value).toBe(''));
    expect(writes(calls).map((call) => [call.path, call.body])).toEqual([[REMINDERS, { text: 'Call Friday', today: todayStr() }]]);
  });

  it('keeps an undated follow-up and its note, and focuses the line', async () => {
    const { client, calls } = answers((call) => call.path === REMINDERS
      ? Response.json({ error: 'reminder_date_missing', message: 'No clear date.' }, { status: 422 }) : undefined);
    render(NoteComposer, { client, personID: 7 });

    await type(note(), 'Talked about the deck');
    await type(followUp(), 'Send the deck');
    await save();

    expect(await screen.findByText('Add a date to the follow-up, such as "Friday".')).toBeDefined();
    await waitFor(() => expect(document.activeElement).toBe(followUp()));
    expect(writes(calls).map((call) => call.path)).toEqual([REMINDERS]);
    expect(note().value).toBe('Talked about the deck');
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

  it('inserts a mention token for a person other than this one, telling namesakes apart', async () => {
    const { client, calls } = fakeClient((call) => call.path === '/api/v1/people/directory'
      ? Response.json({ people: [
        { id: 7, display_name: 'Alex Vale', organizations: [] },
        { id: 12, display_name: 'Rowan Vale', organizations: ['Example Labs'] },
        { id: 13, display_name: 'Rowan Vale', organizations: ['Sample Studio'] },
      ] }) : undefined);
    render(NoteComposer, { client, personID: 7 });

    await type(note(), '@vale');
    const options = await screen.findAllByRole('option');
    expect(options.map((option) => option.textContent?.replace(/\s+/g, ' ').trim())).toEqual(['Rowan ValeExample Labs', 'Rowan ValeSample Studio']);
    await fireEvent.mouseDown(options[1]!);

    await waitFor(() => expect(note().value).toBe('@[Rowan Vale](person:13) '));
    expect(calls.at(-1)?.query.q).toBe('vale');
  });

  it('keeps the words another tab typed during a save, and clears the rest', async () => {
    let release!: (response: Response) => void;
    const held = new Promise<Response>((resolve) => release = resolve);
    const { client, calls } = answers((call) => ENTRIES.test(call.path) ? held : undefined);
    render(NoteComposer, { client, personID: 7 });
    note().focus();
    await type(note(), 'First words');
    await fireEvent.click(screen.getByRole('radio', { name: 'Call' }));
    await fireEvent.keyDown(note(), { key: 'Enter', metaKey: true });
    await waitFor(() => expect(writes(calls)).toHaveLength(1));
    await waitFor(() => expect(note().disabled).toBe(true));
    // A browser drops focus from a control that becomes disabled; jsdom does not.
    note().disabled = false;
    note().blur();
    note().disabled = true;
    expect(document.activeElement).toBe(document.body);
    // The other tab's composer is not disabled: it writes the shared draft.
    const key = Object.keys(localStorage).find((stored) => localStorage.getItem(stored) === 'First words')!;
    localStorage.setItem(key, 'First words and a lot more');
    window.dispatchEvent(new StorageEvent('storage', { key }));
    release(Response.json(entry(41), { status: 201 }));

    await waitFor(() => expect(document.activeElement).toBe(note()));
    expect(note().disabled).toBe(false);
    expect(note().value).toBe('First words and a lot more');
    expect(textDraft('note', '7', 'kind').read()).toBe('');
  });

  it('shows and saves the same day on a page left open past midnight', async () => {
    vi.useFakeTimers({ toFake: ['Date'], now: new Date(2027, 0, 1, 23, 59) });
    try {
      const { client, calls } = answers();
      render(NoteComposer, { client, personID: 7 });
      vi.setSystemTime(new Date(2027, 0, 2, 0, 1));
      await type(note(), 'Late call');
      await type(followUp(), 'Call Friday');
      expect(screen.getByRole('button', { name: /Note date/ }).textContent?.trim()).toBe('Jan 2, 2027');
      await waitFor(() => expect(calls.find((call) => call.query.dry_run)?.body).toMatchObject({ today: '2027-01-02' }));
      await save();

      await waitFor(() => expect(writes(calls)).toHaveLength(1));
      expect(writes(calls)[0]?.body).toMatchObject({ today: '2027-01-02', source_entry: { date: '2027-01-02' } });
    } finally {
      vi.useRealTimers();
    }
  });

  it('dates a files-only note started past midnight on the new day', async () => {
    vi.useFakeTimers({ toFake: ['Date'], now: new Date(2027, 0, 1, 23, 59) });
    try {
      const { client, calls } = answers((call) => call.path === FILES ? attached(pdf) : undefined);
      render(NoteComposer, { client, personID: 7 });
      vi.setSystemTime(new Date(2027, 0, 2, 0, 1));
      await attach(pdf);
      await save();

      await waitFor(() => expect(paths(calls)).toEqual(['/api/v1/days/2027-01-02/entries', FILES]));
    } finally {
      vi.useRealTimers();
    }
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
    expect(writes(calls)).toMatchObject([{ path: REMINDERS, body: { source_entry: { date: '2026-01-05', kind: 'meeting' } } }]);
    second.unmount();

    // A date left without note text is not restored.
    textDraft('note', '7', 'date').write('2026-01-05');
    render(NoteComposer, { client, personID: 7 });
    calls.length = 0;
    await type(note(), 'Later words');
    await save();
    await waitFor(() => expect(writes(calls)[0]?.path).toBe(`/api/v1/days/${todayStr()}/entries`));
  });
});
