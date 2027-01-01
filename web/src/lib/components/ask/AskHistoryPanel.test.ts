import { fireEvent, render, screen } from '@testing-library/svelte';
import { expect, it, vi } from 'vitest';
import { createAPIClient } from '../../api/client';
import { AskHistory } from '../../ask-history.svelte';
import AskHistoryPanel from './AskHistoryPanel.svelte';

const row = { id: 1, question: 'Zürich', result_count: 7, run_count: 3, pinned: false, last_run_at: '2026-12-01' };

async function show() {
  const fetchFn = vi.fn<typeof fetch>().mockResolvedValueOnce(Response.json({ entries: [row] }));
  const history = new AskHistory(createAPIClient(fetchFn), vi.fn());
  const onchoose = vi.fn();
  render(AskHistoryPanel, { history, onchoose, onclose: vi.fn() });
  const filter = await screen.findByRole('searchbox', { name: 'Filter questions' });
  return { fetchFn, filter, onchoose };
}

it('filters, pins, dates refreshed questions and replays a question', async () => {
  vi.useFakeTimers({ toFake: ['Date'] });
  try {
    const { fetchFn, filter, onchoose } = await show();
    expect(screen.getByText('×3')).toBeDefined();
    await fireEvent.input(filter, { target: { value: 'Porto' } });
    expect(screen.getByText('No matching questions')).toBeDefined();
    await fireEvent.input(filter, { target: { value: 'ZURICH' } });
    vi.setSystemTime(Date.now() + 300_000);
    const pinned = { ...row, pinned: true };
    const latest = { ...row, id: 2, question: 'Porto', last_run_at: new Date().toISOString() };
    fetchFn.mockResolvedValueOnce(Response.json(pinned)).mockResolvedValueOnce(Response.json({ entries: [pinned, latest] }));
    await fireEvent.click(screen.getByRole('button', { name: 'Pin Zürich' }));
    await screen.findByRole('heading', { name: 'Pinned' });
    expect(await (fetchFn.mock.calls[1]![0] as Request).json()).toEqual({ pinned: true });
    await fireEvent.input(filter, { target: { value: '' } });
    await screen.findByText('Porto');
    expect(screen.getByText('7 people · now')).toBeDefined();
    await fireEvent.click(screen.getByText('Zürich'));
    expect(onchoose).toHaveBeenCalledWith('Zürich');
  } finally {
    vi.useRealTimers();
  }
});

it('requires confirmation, keeps failed clears in the dialog and allows retry', async () => {
  const { fetchFn } = await show();
  fetchFn.mockResolvedValueOnce(new Response(null, { status: 500 })).mockResolvedValueOnce(new Response(null, { status: 204 }));
  await fireEvent.click(screen.getByRole('button', { name: 'Clear' }));
  expect(fetchFn).toHaveBeenCalledOnce();
  const confirm = screen.getByRole('button', { name: 'Clear history' });
  await fireEvent.click(confirm);
  await screen.findByText('Could not clear history');
  expect(screen.getByText('Zürich')).toBeDefined();
  await fireEvent.click(confirm);
  await screen.findByText('No questions yet');
  expect(screen.queryByRole('searchbox')).toBeNull();
});
