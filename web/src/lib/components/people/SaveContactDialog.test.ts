import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { describe, expect, it, vi } from 'vitest';
import { createAPIClient } from '../../api/client';
import SaveContactDialog from './SaveContactDialog.svelte';

const counts = { created: 0, with_history: 0, matched: 0, review: 0, failed: 0, skipped: 0 };
const entry = (ordinal: number, name: string, outcome: string) => ({ ordinal, name, outcome });
const report = (overrides: Record<string, unknown> = {}) => ({
  format: 'vcard', file_name: 'ada.vcf', status: 'preview', created_at: '2026-01-01T12:00:00Z', message_id: 11,
  counts: { ...counts, created: 1 }, left_out: [], preview_token: 'token-1',
  entries: [entry(1, 'Ada Example', 'created')], ...overrides,
});
const saved = (overrides: Record<string, unknown> = {}) =>
  Response.json(report({ status: 'complete', id: 1, preview_token: undefined, ...overrides }), { status: 201 });
const team = {
  counts: { ...counts, created: 1, with_history: 1, matched: 1, review: 1 }, file_name: 'team.vcf',
  entries: [entry(1, 'Ada Example', 'created'), entry(2, 'Bo Example', 'with_history'), entry(3, 'Cy Example', 'matched'), entry(4, 'Di Example', 'review')],
};

const unconfirmed = "msgvault couldn't confirm that this was saved. Save again to finish or see the result.";

type Body = { attachment_id: number; apply: boolean; preview_token?: string };
type Handler = (body: Body) => Response | Promise<Response> | undefined;

/** Answers the two routes the dialog calls; `handle` overrides the import route. */
function fakeDaemon(handle: Handler = () => undefined) {
  const posts: { request: Request; body: Body }[] = [];
  const client = createAPIClient(async (input) => {
    const request = input as Request;
    if (new URL(request.url).pathname.endsWith('/carddav/books')) return Response.json({ books: [] });
    const body = await request.clone().json() as Body;
    posts.push({ request, body });
    return await handle(body) ?? (body.apply ? saved() : Response.json(report()));
  });
  return { client, posts };
}

function open(daemon: ReturnType<typeof fakeDaemon>) {
  const onclose = vi.fn();
  const openDuplicates = vi.fn();
  const contactsSaved = vi.fn();
  const view = render(SaveContactDialog, {
    props: { client: daemon.client, attachmentID: 7, filename: 'ada.vcf', onclose },
    context: new Map([['msgvault:open-duplicates', openDuplicates], ['msgvault:contacts-saved', contactsSaved]]),
  });
  return { view, onclose, openDuplicates, contactsSaved };
}

const button = (name: string) => screen.getByRole('button', { name });

describe('SaveContactDialog', () => {
  it.each([
    { result: {}, heading: 'Saved Ada Example', line: '1 new person' },
    { result: { counts: { ...counts, failed: 1 }, entries: [entry(1, '', 'failed')] }, heading: 'Nothing was saved from ada.vcf', line: '1 could not be imported' },
  ])('previews one card and reports "$heading" after Save', async ({ result, heading, line }) => {
    const daemon = fakeDaemon((body) => body.apply ? saved(result) : undefined);
    const { contactsSaved, onclose } = open(daemon);
    expect(screen.getByText('Reading ada.vcf…')).toBeDefined();
    await screen.findByRole('heading', { name: 'Ada Example' });
    expect(screen.getByRole('dialog', { name: 'Save contact' })).toBeDefined();
    expect(screen.getByText('Nothing is saved yet.')).toBeDefined();
    // One person is already named by the heading, so the line opens to nothing.
    expect(screen.getByText('1 new person').tagName).toBe('P');
    expect(daemon.posts.map((post) => post.body)).toEqual([{ attachment_id: 7, apply: false }]);
    expect(contactsSaved).not.toHaveBeenCalled();

    await fireEvent.click(button('Save'));
    await waitFor(() => expect(document.activeElement?.textContent).toBe(heading));
    expect(screen.getByText(line)).toBeDefined();
    expect(daemon.posts[1]!.body).toEqual({ attachment_id: 7, apply: true, preview_token: 'token-1' });
    expect(contactsSaved).toHaveBeenCalledOnce();
    expect(screen.queryByRole('button', { name: 'Review possible duplicates' })).toBeNull();
    await fireEvent.click(button('Done'));
    expect(onclose).toHaveBeenCalledOnce();
  });

  it('names several cards under their lines and offers the review without a number', async () => {
    const daemon = fakeDaemon((body) => body.apply ? saved(team) : Response.json(report(team)));
    const { openDuplicates, onclose } = open(daemon);
    await screen.findByRole('heading', { name: 'team.vcf' });
    expect(screen.getByRole('dialog', { name: 'Save contacts' })).toBeDefined();
    await fireEvent.click(screen.getByText('2 new people'));
    expect(screen.getAllByText('Bo Example').length).toBeGreaterThan(0);
    expect(screen.getByText('Ada Example')).toBeDefined();
    await fireEvent.click(screen.getByText('1 matched a saved person'));
    expect(screen.getByText('Cy Example')).toBeDefined();

    await fireEvent.click(button('Save'));
    await screen.findByRole('heading', { name: 'Saved contacts from team.vcf' });
    await fireEvent.click(button('Review possible duplicates'));
    expect(openDuplicates).toHaveBeenCalledOnce();
    expect(onclose).toHaveBeenCalledOnce();
  });

  it.each([
    [403, 'This token cannot import contacts', "Couldn't read this contact card.", true],
    [404, "msgvault doesn't have this file's contents.", "msgvault doesn't have this file's contents.", false],
    [413, 'This file has more than 20 contacts. Download it, then import it in Settings › Contacts.', 'This file has more than 20 contacts. Download it, then import it in Settings › Contacts.', false],
    [413, 'This file is larger than 10 MB. Download it, split it, and import each part in Settings › Contacts.', 'This file is larger than 10 MB. Download it, split it, and import each part in Settings › Contacts.', false],
    [422, 'This file has no contacts.', 'This file has no contacts.', false],
    [500, 'File content does not match its saved hash', "Couldn't read this contact card.", true],
  ])('explains a %s preview answer', async (status, sent, shown, detailed) => {
    const daemon = fakeDaemon(() => Response.json({ error: 'synthetic', message: sent }, { status }));
    const { onclose, contactsSaved } = open(daemon);
    await screen.findByText(shown);
    expect(screen.queryByText('Details') !== null).toBe(detailed);
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull();
    // The header's × and the footer's button share the name.
    await fireEvent.click(screen.getAllByRole('button', { name: 'Close' }).at(-1)!);
    expect(onclose).toHaveBeenCalledOnce();
    expect(contactsSaved).not.toHaveBeenCalled();
  });

  it('previews again, without saving, when the preview has expired', async () => {
    const daemon = fakeDaemon((body) => body.apply
      ? Response.json({ error: 'contact_import_preview_required', message: 'Preview this file again' }, { status: 409 })
      : undefined);
    const { contactsSaved } = open(daemon);
    await screen.findByRole('heading', { name: 'Ada Example' });
    await fireEvent.click(button('Save'));
    await screen.findByText('The earlier preview expired. Check this one, then save.');
    expect(daemon.posts.map((post) => post.body.apply)).toEqual([false, true, false]);
    expect(button('Save')).toBeDefined();
    expect(contactsSaved).not.toHaveBeenCalled();
  });

  it('resends a failed or lost save with the same preview token', async () => {
    let saves = 0;
    const daemon = fakeDaemon((body) => {
      if (!body.apply) return undefined;
      saves += 1;
      if (saves === 1) throw new TypeError('Failed to fetch');
      if (saves === 2) return Response.json({ error: 'internal_error', message: 'Synthetic detail' }, { status: 500 });
      return undefined;
    });
    const { contactsSaved } = open(daemon);
    await screen.findByRole('heading', { name: 'Ada Example' });
    await fireEvent.click(button('Save'));
    await screen.findByText(unconfirmed);
    expect(contactsSaved).toHaveBeenCalledOnce();
    await fireEvent.click(button('Save again'));
    await screen.findByText('Synthetic detail');
    await fireEvent.click(button('Save again'));
    await screen.findByRole('heading', { name: 'Saved Ada Example' });
    expect(daemon.posts.map((post) => post.body.preview_token)).toEqual([undefined, 'token-1', 'token-1', 'token-1']);
    expect(contactsSaved).toHaveBeenCalledTimes(3);
  });

  it('saves once on a double click and stays open until the save ends', async () => {
    let finish = () => {};
    const daemon = fakeDaemon((body) => body.apply ? new Promise<Response>((resolve) => { finish = () => resolve(saved()); }) : undefined);
    const { onclose } = open(daemon);
    await screen.findByRole('heading', { name: 'Ada Example' });
    const save = button('Save');
    void fireEvent.click(save);
    await fireEvent.click(save);
    await waitFor(() => expect(daemon.posts).toHaveLength(2));
    for (const name of ['Cancel', 'Close']) expect((button(name) as HTMLButtonElement).disabled).toBe(true);
    // A busy button stays focusable and ignores clicks.
    await fireEvent.click(save);
    await fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' });
    await fireEvent.click(button('Close'));
    expect(onclose).not.toHaveBeenCalled();
    finish();
    await screen.findByRole('heading', { name: 'Saved Ada Example' });
    expect(daemon.posts).toHaveLength(2);
  });

  it('stops a preview when it is closed', async () => {
    const daemon = fakeDaemon(() => new Promise<Response>(() => {}));
    const { view } = open(daemon);
    await waitFor(() => expect(daemon.posts).toHaveLength(1));
    view.unmount();
    expect(daemon.posts[0]!.request.signal.aborted).toBe(true);
  });

  it('lets a save finish and refreshes after the page is left', async () => {
    let finish = () => {};
    const daemon = fakeDaemon((body) => body.apply ? new Promise<Response>((resolve) => { finish = () => resolve(saved()); }) : undefined);
    const { view, contactsSaved } = open(daemon);
    await screen.findByRole('heading', { name: 'Ada Example' });
    await fireEvent.click(button('Save'));
    await waitFor(() => expect(daemon.posts).toHaveLength(2));
    view.unmount();
    expect(daemon.posts[1]!.request.signal.aborted).toBe(false);
    finish();
    await waitFor(() => expect(contactsSaved).toHaveBeenCalledOnce());
  });
});
