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
  const onclose = vi.fn();
  render(AskHistoryPanel, { history, onchoose, onclose });
  const filter = await screen.findByRole('searchbox', { name: 'Filter questions' });
  return { fetchFn, filter, onchoose, onclose };
}

it('dates a new question against the time the rows refresh', async () => {
  vi.useFakeTimers({ toFake: ['Date'] });
  try {
    const { fetchFn } = await show();
    vi.setSystemTime(Date.now() + 300_000);
    const pinned = { ...row, pinned: true };
    const latest = { ...row, id: 2, question: 'Porto', last_run_at: new Date().toISOString() };
    fetchFn.mockResolvedValueOnce(Response.json(pinned)).mockResolvedValueOnce(Response.json({ entries: [pinned, latest] }));
    await fireEvent.click(screen.getByRole('button', { name: 'Pin Zürich' }));
    await screen.findByText('Porto');
    expect(screen.getByText('7 people · now')).toBeDefined();
  } finally {
    vi.useRealTimers();
  }
});

it('closes on the first Escape after deleting the last filtered question', async () => {
  const { filter, onclose } = await show();
  await fireEvent.input(filter, { target: { value: 'Zurich' } });
  await fireEvent.click(screen.getByRole('button', { name: 'Delete Zürich' }));
  await screen.findByText('No questions yet');
  await fireEvent.keyDown(document.body, { key: 'Escape' });
  expect(onclose).toHaveBeenCalledOnce();
});

it('filters, pins and replays a question', async () => {
  const { fetchFn, filter, onchoose, onclose } = await show();
  expect(screen.getByText('×3')).toBeDefined();
  await fireEvent.input(filter, { target: { value: 'Porto' } });
  expect(screen.getByText('No matching questions')).toBeDefined();
  await fireEvent.keyDown(filter, { key: 'Escape' });
  expect(onclose).not.toHaveBeenCalled();
  expect((filter as HTMLInputElement).value).toBe('');
  await fireEvent.input(filter, { target: { value: 'ZURICH' } });
  const pinned = { ...row, pinned: true };
  fetchFn.mockResolvedValueOnce(Response.json(pinned)).mockResolvedValueOnce(Response.json({ entries: [pinned] }));
  await fireEvent.click(screen.getByRole('button', { name: 'Pin Zürich' }));
  await screen.findByRole('heading', { name: 'Pinned' });
  expect(await (fetchFn.mock.calls[1]![0] as Request).json()).toEqual({ pinned: true });
  await fireEvent.click(screen.getByText('Zürich'));
  expect(onchoose).toHaveBeenCalledWith('Zürich');
});

it('requires confirmation, keeps failed clears in the dialog and allows retry', async () => {
  const { fetchFn } = await show();
  fetchFn.mockResolvedValueOnce(new Response(null, { status: 500 })).mockResolvedValueOnce(new Response(null, { status: 204 }));
  await fireEvent.click(screen.getByRole('button', { name: 'Clear' }));
  expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Cancel' }));
  expect(fetchFn).toHaveBeenCalledOnce();
  const confirm = screen.getByRole('button', { name: 'Clear history' });
  await fireEvent.click(confirm);
  await screen.findByText('Could not clear history');
  expect(screen.getByText('Zürich')).toBeDefined();
  await fireEvent.click(confirm);
  await screen.findByText('No questions yet');
  expect(screen.queryByRole('searchbox')).toBeNull();
});
