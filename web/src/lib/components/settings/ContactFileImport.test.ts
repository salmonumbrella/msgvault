import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { File as NodeFile } from 'node:buffer';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import { createAPIClient } from '../../api/client';
import ContactFileImport from './ContactFileImport.svelte';

const counts = { created: 0, with_history: 0, matched: 0, review: 0, failed: 0, skipped: 0 };
const report = (overrides: Record<string, unknown> = {}) => ({
  format: 'vcard', file_name: 'Contacts.vcf', status: 'preview', created_at: '2026-01-01T12:00:00Z',
  counts: { ...counts, created: 2 }, left_out: [], preview_token: 'token-1', ...overrides,
});
const book = (name: string, publish_policy: string) => ({
  id: name.length, name, publish_policy, url: 'https://contacts.example.com/', connection: 'work',
  subscribed: true, lookup_source: true, write_target: publish_policy === 'all', needs_full_reconcile: false,
});
// jsdom's File is not a body Node's Request can read; Node's own is.
const vcf = (name = 'Contacts.vcf') => new NodeFile(['BEGIN:VCARD\nFN:Mira Example\nEND:VCARD\n'], name) as unknown as File;

const unconfirmed = "msgvault couldn't confirm that the import finished. Anyone already saved stays saved. Import again to finish or see the result.";

type Handler = (url: URL, request: Request) => Response | undefined | Promise<Response | undefined>;

/** Answers the three routes the section calls; `handle` overrides any of them. */
function fakeDaemon(handle: Handler = () => undefined) {
  const requests: Request[] = [];
  const client = createAPIClient(async (input) => {
    const request = input as Request;
    requests.push(request);
    const url = new URL(request.url);
    const custom = await handle(url, request);
    if (custom) return custom;
    if (url.pathname.endsWith('/carddav/books')) return Response.json({ books: [] });
    if (request.method === 'GET') return Response.json({ imports: [] });
    if (url.searchParams.get('dry_run') === 'true') return Response.json(report());
    return Response.json(report({ status: 'complete', id: 1, preview_token: undefined }), { status: 201 });
  });
  const uploads = () => requests.filter((request) => request.method === 'POST');
  return { client, requests, uploads };
}

async function choose(file: File, container: HTMLElement): Promise<void> {
  await fireEvent.change(container.querySelector('input[type="file"]')!, { target: { files: [file] } });
}

describe('ContactFileImport', () => {
  it.each(['Contacts.vcf', 'Contacts.vcard'])('previews %s and saves it only on Import', async (name) => {
    let saved = false;
    const daemon = fakeDaemon((url, request) => {
      if (request.method === 'GET' && url.pathname.endsWith('/people/imports'))
        return Response.json({ imports: saved ? [report({ id: 1, status: 'complete' })] : [] });
      if (request.method === 'POST' && !url.searchParams.has('dry_run')) {
        saved = true;
        return Response.json(report({
          status: 'complete', id: 1, counts: { ...counts, created: 2, with_history: 1, review: 1, skipped: 1 },
          entries: [{ ordinal: 4, name: '', outcome: 'skipped', error: 'no_name' }],
        }), { status: 201 });
      }
    });
    const openDuplicates = vi.fn();
    const onDirectoryChange = vi.fn();
    const view = render(ContactFileImport, {
      props: { client: daemon.client, onDirectoryChange },
      context: new Map([['msgvault:open-duplicates', openDuplicates]]),
    });
    await choose(vcf(name), view.container);
    await screen.findByText('Nothing is saved yet.');
    expect(daemon.uploads()).toHaveLength(1);
    const preview = daemon.uploads()[0]!;
    expect(Object.fromEntries(new URL(preview.url).searchParams))
      .toEqual({ format: 'vcard', file_name: name, dry_run: 'true' });
    expect(onDirectoryChange).not.toHaveBeenCalled();

    await fireEvent.click(screen.getByRole('button', { name: 'Import' }));
    await waitFor(() => expect(document.activeElement?.textContent).toBe(`Imported ${name}`));
    const save = daemon.uploads()[1]!;
    expect(Object.fromEntries(new URL(save.url).searchParams))
      .toEqual({ format: 'vcard', file_name: name, preview_token: 'token-1' });
    const sent = await preview.text();
    expect(sent).toContain('FN:Mira Example');
    expect(await save.text()).toBe(sent);
    expect(screen.getByText('Entry 4: no name')).toBeDefined();
    expect(screen.getByText("Contacts to review may be saved as separate people. They aren't included in the new people count.")).toBeDefined();
    await screen.findByRole('list', { name: 'Recent imports' });
    expect(onDirectoryChange).toHaveBeenCalledOnce();
    await fireEvent.click(screen.getByRole('button', { name: 'Review 1 possible duplicate' }));
    expect(openDuplicates).toHaveBeenCalledOnce();
  });

  it.each([
    ['a book on any connection publishes everyone', () => Response.json({ books: [book('Family', 'manual'), book('Team', 'all')] }),
      'Team is set to publish everyone you save. New people from this file can be published there when it syncs.'],
    ['the books cannot be read', () => Response.json({ error: 'carddav_failed' }, { status: 500 }),
      "Couldn't check your address books. If one is set to publish everyone, new people from this file may be published too."],
    ['every book publishes by hand', () => Response.json({ books: [book('Family', 'manual')] }), undefined],
  ] as const)('warns before saving when %s', async (_case, books, warning) => {
    const daemon = fakeDaemon((url) => url.pathname.endsWith('/carddav/books') ? books() : undefined);
    const view = render(ContactFileImport, { client: daemon.client });
    await choose(vcf(), view.container);
    await screen.findByRole('button', { name: 'Import' });
    expect(new URL(daemon.requests.find((r) => r.url.includes('/carddav/books'))!.url).search).toBe('');
    if (warning) expect(screen.getByText(warning)).toBeDefined();
    else expect(screen.queryByText(/publish/)).toBeNull();
  });

  it('previews again, without saving, when the preview has expired', async () => {
    const daemon = fakeDaemon((url, request) => request.method === 'POST' && !url.searchParams.has('dry_run')
      ? Response.json({ error: 'contact_import_preview_required', message: 'Preview this file again' }, { status: 409 })
      : undefined);
    const view = render(ContactFileImport, { client: daemon.client });
    await choose(vcf(), view.container);
    await fireEvent.click(await screen.findByRole('button', { name: 'Import' }));
    await screen.findByText('The earlier preview expired. Check this one, then import.');
    expect(daemon.uploads().map((r) => new URL(r.url).searchParams.get('dry_run'))).toEqual(['true', null, 'true']);
    expect(screen.getByRole('button', { name: 'Import' })).toBeDefined();
  });

  it('resends a failed save with the same preview token and lists it as not finished', async () => {
    let saves = 0;
    const daemon = fakeDaemon((url, request) => {
      if (request.method === 'GET' && url.pathname.endsWith('/people/imports'))
        return Response.json({ imports: saves > 0 ? [report({ id: 1, status: 'interrupted' })] : [] });
      if (request.method === 'POST' && !url.searchParams.has('dry_run')) {
        // The connection drops, the daemon answers with a failure, then with the report.
        saves += 1;
        if (saves === 1) throw new TypeError('Failed to fetch');
        if (saves === 2) return Response.json({ error: 'internal_error', message: 'Synthetic detail' }, { status: 500 });
      }
    });
    const onDirectoryChange = vi.fn();
    const view = render(ContactFileImport, { client: daemon.client, onDirectoryChange });
    await choose(vcf(), view.container);
    await fireEvent.click(await screen.findByRole('button', { name: 'Import' }));
    await screen.findByText(unconfirmed);
    expect(await screen.findByText('Not finished')).toBeDefined();
    expect(onDirectoryChange).toHaveBeenCalledOnce();
    await fireEvent.click(screen.getByRole('button', { name: 'Import again' }));
    await screen.findByText('Synthetic detail');
    await fireEvent.click(screen.getByRole('button', { name: 'Import again' }));
    await screen.findByText('Imported Contacts.vcf');
    expect(daemon.uploads().map((r) => new URL(r.url).searchParams.get('preview_token')))
      .toEqual([null, 'token-1', 'token-1', 'token-1']);
  });

  it.each([
    [413, 'This file has more than 5,000 contacts. Split it and import each part.'],
    [422, 'No contact that can be imported was found. Groups, unreadable cards and entries without a name are skipped, so check the file.'],
    [400, "msgvault can't read this as an Apple export. Check that you picked the right tab."],
    [503, "Couldn't preview this file."],
  ])('explains a %s preview answer', async (status, message) => {
    const daemon = fakeDaemon((_url, request) => request.method === 'POST'
      ? Response.json({ error: 'synthetic', message: 'Synthetic detail' }, { status })
      : undefined);
    const view = render(ContactFileImport, { client: daemon.client });
    await choose(vcf(), view.container);
    await screen.findByText(message);
    expect(screen.queryByRole('button', { name: 'Import' })).toBeNull();
  });

  it.each([
    ['a file over 10 MiB', new File([new Uint8Array(10 * 1024 * 1024 + 1)], 'Contacts.vcf'), 'This file is larger than 10 MB. Split it and import each part.'],
    ['a file of another kind', new File(['x'], 'notes.txt'), 'Choose a .vcf or .vcard file.'],
  ])('sends nothing for %s', async (_case, file, message) => {
    const daemon = fakeDaemon();
    const view = render(ContactFileImport, { client: daemon.client });
    await choose(file, view.container);
    await screen.findByText(message);
    expect(daemon.uploads()).toHaveLength(0);
  });

  it('aborts a preview when the page is left', async () => {
    const daemon = fakeDaemon((_url, request) => request.method === 'POST' ? new Promise<Response>(() => {}) : undefined);
    const view = render(ContactFileImport, { client: daemon.client });
    await choose(vcf(), view.container);
    await screen.findByText('Reading Contacts.vcf…');
    await waitFor(() => expect(daemon.uploads()).toHaveLength(1));
    view.unmount();
    expect(daemon.uploads()[0]!.signal.aborted).toBe(true);
  });

  describe.each([
    ['while a save was running', false],
    ['after a save ended', true],
  ] as const)('on a page opened %s', (_when, endedFirst) => {
    it.each([
      ['the result', 201, report({ id: 1, status: 'complete' }), 'Imported Contacts.vcf', 2, 1],
      ['the failure', 500, { error: 'internal_error', message: 'Synthetic detail' },
        unconfirmed, 2, 1],
      ['a renewed preview', 409, { error: 'contact_import_preview_required' },
        'The earlier preview expired. Check this one, then import.', 3, 0],
    ])('shows %s', async (_case, status, body, text, uploads, refreshes) => {
      let ended = false;
      let finish = () => {};
      const daemon = fakeDaemon((url, request) => {
        if (request.method === 'GET' && url.pathname.endsWith('/people/imports'))
          return Response.json({ imports: ended && status !== 409 ? [report({ id: 1, status: 'complete' })] : [] });
        if (request.method === 'POST' && !url.searchParams.has('dry_run')) {
          return new Promise<Response>((resolve) => {
            finish = () => {
              ended = true;
              resolve(Response.json(body, { status }));
            };
          });
        }
      });
      // The section keeps a save in flight outside the instance; none may reach the next test.
      onTestFinished(async () => {
        finish();
        const last = render(ContactFileImport, { client: daemon.client });
        await waitFor(() => expect(screen.queryByText('Importing contacts…')).toBeNull());
        last.unmount();
      });
      const onDirectoryChange = vi.fn();
      const left = render(ContactFileImport, { client: daemon.client, onDirectoryChange });
      await choose(vcf(), left.container);
      await fireEvent.click(await screen.findByRole('button', { name: 'Import' }));
      await waitFor(() => expect(daemon.uploads()).toHaveLength(2));
      left.unmount();
      expect(daemon.uploads()[1]!.signal.aborted).toBe(false);

      if (endedFirst) {
        finish();
        await new Promise((done) => setTimeout(done));
      }
      render(ContactFileImport, { client: daemon.client, onDirectoryChange });
      expect(screen.getByText('Importing contacts…')).toBeDefined();
      finish();
      const shown = await screen.findByText(text);
      expect(screen.queryByText('Importing contacts…')).toBeNull();
      // Only a finished result has a heading to take focus.
      if (status === 201) await waitFor(() => expect(document.activeElement).toBe(shown));
      if (status !== 409) await screen.findByRole('list', { name: 'Recent imports' });
      expect(daemon.uploads()).toHaveLength(uploads);
      expect(onDirectoryChange).toHaveBeenCalledTimes(refreshes);
    });
  });

  it('links a recent import saved from a message back to it', async () => {
    const daemon = fakeDaemon((url, request) => request.method === 'GET' && url.pathname.endsWith('/people/imports')
      ? Response.json({ imports: [
        report({ id: 2, file_name: 'ada.vcf', status: 'complete', message_id: 11 }),
        report({ id: 1, status: 'complete' }),
      ] })
      : undefined);
    render(ContactFileImport, { client: daemon.client });
    expect((await screen.findByRole('link', { name: 'ada.vcf' })).getAttribute('href')).toBe('/messages/11');
    expect(screen.queryByRole('link', { name: 'Contacts.vcf' })).toBeNull();
    expect(screen.getByText('Contacts.vcf')).toBeDefined();
  });

  it('remembers the tab, and falls back to Apple for an unknown stored one', async () => {
    localStorage.setItem('msgvault.contactImportSource', 'myspace');
    const first = render(ContactFileImport, { client: fakeDaemon().client });
    expect(screen.getByRole('tab', { name: 'Apple' }).getAttribute('aria-selected')).toBe('true');
    await fireEvent.click(screen.getByRole('tab', { name: 'LinkedIn' }));
    first.unmount();
    render(ContactFileImport, { client: fakeDaemon().client });
    expect(screen.getByRole('tab', { name: 'LinkedIn' }).getAttribute('aria-selected')).toBe('true');
    expect(screen.getByText('Connections.csv only')).toBeDefined();
    // Another browser tab choosing a source leaves this page where it is.
    localStorage.setItem('msgvault.contactImportSource', 'google');
    // The test setup's localStorage isn't jsdom's Storage, which StorageEvent's constructor demands.
    const external = new StorageEvent('storage', { key: 'msgvault.contactImportSource' });
    Object.defineProperty(external, 'storageArea', { value: localStorage });
    await fireEvent(window, external);
    expect(screen.getByRole('tab', { name: 'LinkedIn' }).getAttribute('aria-selected')).toBe('true');
  });

  it('warns that an earlier Facebook import is not recognised in a newer export', async () => {
    localStorage.setItem('msgvault.contactImportSource', 'facebook');
    const daemon = fakeDaemon();
    const view = render(ContactFileImport, { client: daemon.client });
    await choose(new NodeFile(['{"friends_v2":[{"name":"Mira Example"}]}'], 'friends.json') as unknown as File, view.container);
    await screen.findByText("If you've imported Facebook friends before, a newer export adds them all again.");
  });
});
