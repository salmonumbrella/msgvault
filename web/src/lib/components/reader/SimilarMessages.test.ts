import { fireEvent, render, screen, within } from '@testing-library/svelte';
import { describe, expect, it, vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import type { MessageSummary } from '../../api/generated/models';
import SimilarMessages from './SimilarMessages.svelte';

function summary(id: number, overrides: Partial<MessageSummary> = {}): MessageSummary {
  return {
    id,
    subject: `Message ${id}`,
    snippet: '',
    from: 'sender@example.test',
    to: [],
    labels: [],
    sent_at: '2020-03-02T10:00:00Z',
    size_bytes: 20,
    has_attachments: false,
    hidden_text_present: false,
    ...overrides
  };
}

function serve(responses: () => Response) {
  const fetchFn = vi.fn<typeof fetch>(async () => responses());
  return { fetchFn, client: createAPIClient(fetchFn) };
}

async function toggle() {
  await fireEvent.click(screen.getByRole('button', { name: 'Similar messages' }));
}

describe('SimilarMessages', () => {
  it('asks only when opened and lists rows in the daemon order', async () => {
    const { fetchFn, client } = serve(() =>
      Response.json({
        messages: [
          summary(9, { from_name: 'Ana Example' }),
          summary(3, { subject: '', snippet: 'Lunch on Friday?' }),
          summary(5, { subject: '' })
        ]
      })
    );
    render(SimilarMessages, { props: { client, messageID: 1 } });
    expect(fetchFn).not.toHaveBeenCalled();

    await toggle();
    expect(screen.getByRole('status').textContent).toContain('Loading similar messages');
    await screen.findByRole('link', { name: 'Message 9' });

    const url = new URL((fetchFn.mock.calls[0][0] as Request).url);
    expect(url.pathname).toBe('/api/v1/search/similar');
    expect(Object.fromEntries(url.searchParams)).toEqual({ message_id: '1', exclude_conversation: 'true' });
    const rows = screen.getAllByRole('listitem');
    expect(rows.map((row) => within(row).getByRole('link').textContent)).toEqual(['Message 9', 'Lunch on Friday?', '(no subject)']);
    expect(within(rows[0]).getByRole('link').getAttribute('href')).toBe('/messages/9');
    expect(rows[0].textContent).toContain('Ana Example');
    expect(rows[1].textContent).toContain('sender@example.test');
    expect(rows[0].querySelector('time')?.textContent).toContain('2020');

    await toggle();
    expect(screen.queryByRole('link', { name: 'Message 9' })).toBeNull();
    expect(fetchFn).toHaveBeenCalledTimes(1);
  });

  it('shows no date on a row whose date is unknown', async () => {
    const { client } = serve(() => Response.json({ messages: [summary(4, { sent_at: '0001-01-01T00:00:00Z' })] }));
    render(SimilarMessages, { props: { client, messageID: 1 } });
    await toggle();

    await screen.findByRole('link', { name: 'Message 4' });
    expect(screen.getByRole('listitem').querySelector('time')).toBeNull();
  });

  it.each([
    { code: 'empty', status: 200, shown: 'No similar messages in other conversations.' },
    { code: 'vector_not_enabled', status: 503, detail: 'not configured', shown: 'Search by meaning is off.' },
    { code: 'index_stale', status: 503, detail: 'index stale: run `msgvault embeddings build --full-rebuild` to rebuild', shown: 'The search index needs rebuilding.' },
    { code: 'message_not_embedded', status: 404, detail: 'not indexed', shown: "This message isn't in the semantic index." }
  ])('shows $code without a retry', async ({ code, status, detail, shown }) => {
    const openSettings = vi.fn();
    const { client } = serve(() => Response.json(status === 200 ? { messages: [] } : { error: code, message: detail }, { status }));
    render(SimilarMessages, {
      props: { client, messageID: 1 },
      context: new Map([['msgvault:open-search-settings', openSettings]])
    });
    await toggle();

    await screen.findByText(shown);
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
    if (code === 'vector_not_enabled' || code === 'index_stale') {
      await fireEvent.click(screen.getByRole('button', { name: 'Open Settings' }));
      expect(openSettings).toHaveBeenCalledOnce();
    }
  });

  it("shows the daemon's message for another failure and retries", async () => {
    let calls = 0;
    const { fetchFn, client } = serve(() =>
      ++calls === 1
        ? Response.json({ error: 'index_building', message: 'the index is still being built' }, { status: 503 })
        : Response.json({ messages: [summary(2)] })
    );
    render(SimilarMessages, { props: { client, messageID: 1 } });
    await toggle();

    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toContain('the index is still being built');
    await fireEvent.click(within(alert).getByRole('button', { name: 'Retry' }));
    await screen.findByRole('link', { name: 'Message 2' });
    expect(fetchFn).toHaveBeenCalledTimes(2);
    expect(screen.queryByRole('alert')).toBeNull();
  });
});
