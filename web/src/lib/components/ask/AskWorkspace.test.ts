import { act, fireEvent, render, screen, within } from '@testing-library/svelte';
import { expect, it, vi } from 'vitest';
import { createAPIClient } from '../../api/client';
import { AskHistory } from '../../ask-history.svelte';
import { directoryPerson } from '../../directory/entity-data.test-support';
import AskWorkspace from './AskWorkspace.svelte';

function show(question: string, fetchFn: typeof fetch) {
  const onAsk = vi.fn();
  const onOpenPerson = vi.fn();
  const onOpenPeople = vi.fn();
  const save = vi.fn<typeof fetch>(() => new Promise(() => {}));
  const client = createAPIClient(input => {
    const request = input as Request;
    return request.method === 'POST' && request.url.endsWith('/ask/history') ? save(input) : fetchFn(input);
  });
  const history = new AskHistory(client, vi.fn());
  const view = render(AskWorkspace, { client, history, question, onAsk, onOpenPerson, onOpenPeople });
  const input = screen.getByRole('searchbox', { name: 'Ask about your people' });
  return { ...view, onAsk, onOpenPerson, onOpenPeople, input, save };
}

// The focused area is on the page and holds what replaced the control that had focus.
function expectFocusAround(element: HTMLElement) {
  expect(document.activeElement).not.toBe(document.body);
  expect(screen.getByRole('main').contains(document.activeElement)).toBe(true);
  expect(document.activeElement!.contains(element)).toBe(true);
}

function answer(count: number, total = count) {
  return Response.json({
    question: 'Lisbon', total,
    results: Array.from({ length: count }, (_, id) => ({
      person: directoryPerson(id + 1, { display_name: '' }), approximate: false,
    })),
  });
}

it('commits trimmed drafts and sends only questions with three or more code points', async () => {
  const fetchFn = vi.fn<typeof fetch>(async input =>
    (input as Request).url.endsWith('/ask/starters') ? Response.json({ questions: [] }) : answer(0));
  const { input, onAsk, rerender } = show('', fetchFn);
  for (const question of ['ab', '😀a']) {
    await fireEvent.input(input, { target: { value: ` ${question} ` } });
    await fireEvent.click(screen.getByRole('button', { name: 'Ask' }));
    expect(onAsk).toHaveBeenLastCalledWith(question);
    await rerender({ question });
    expect(screen.getByText('Type 3 or more letters to ask')).toBeDefined();
  }
  expect(fetchFn).toHaveBeenCalledTimes(1);
  expect((fetchFn.mock.calls[0]![0] as Request).url).toMatch(/\/ask\/starters$/);
  await rerender({ question: '😀ab' });
  await screen.findByText('No one matches');
  expect(await (fetchFn.mock.calls[1]![0] as Request).json()).toEqual({ question: '😀ab' });
});

it('asks a starter and offers People when there are none on the next visit', async () => {
  const fetchFn = vi.fn<typeof fetch>()
    .mockResolvedValueOnce(Response.json({ questions: [{ kind: 'place', text: 'Who lives in Lisbon?' }] }))
    .mockResolvedValueOnce(answer(0)).mockResolvedValueOnce(Response.json({ questions: [] }));
  const { onAsk, rerender, onOpenPeople } = show('', fetchFn);
  await fireEvent.click(await screen.findByText('Who lives in Lisbon?'));
  expect(onAsk).toHaveBeenCalledWith('Who lives in Lisbon?');
  await rerender({ question: 'Who lives in Lisbon?' });
  await screen.findByText('No one matches');
  await rerender({ question: '' });
  await fireEvent.click(await screen.findByText('Go to People'));
  expect(onOpenPeople).toHaveBeenCalledOnce();
});

it('still accepts a question after starters fail and shows the answer before saving finishes', async () => {
  const { input, rerender, save } = show('', vi.fn<typeof fetch>().mockRejectedValueOnce(new Error()).mockResolvedValueOnce(answer(30, 35)));
  await act(async () => {});
  expect(screen.queryByText('Go to People')).toBeNull();
  expect(screen.getByText('Type 3 or more letters to ask')).toBeDefined();
  await fireEvent.input(input, { target: { value: 'Lisbon' } });
  await fireEvent.click(screen.getByRole('button', { name: 'Ask' }));
  await rerender({ question: 'Lisbon' });
  await screen.findByText('30 of 35 matches');
  expect(await (save.mock.calls[0]![0] as Request).json()).toEqual({ question: 'Lisbon', result_count: 35 });
});

it('skips a restored answer until Ask is pressed', async () => {
  const { save } = show('Lisbon', async () => answer(1));
  await screen.findByText('1 match');
  expect(save).not.toHaveBeenCalled();
  await fireEvent.click(screen.getByRole('button', { name: 'Ask' }));
  await screen.findByText('1 match');
  expect(save).toHaveBeenCalledOnce();
});

it('replays the same question over an edited draft and focuses the answer', async () => {
  const fetchFn = vi.fn<typeof fetch>().mockResolvedValueOnce(answer(1))
    .mockResolvedValueOnce(Response.json({ entries: [
      { id: 1, question: 'Lisbon', result_count: 1, run_count: 1, pinned: false, last_run_at: '2026-12-01' },
    ] })).mockResolvedValueOnce(answer(0));
  const { input } = show('Lisbon', fetchFn);
  await screen.findByText('1 match');
  await fireEvent.input(input, { target: { value: 'Porto' } });
  await fireEvent.click(screen.getByRole('button', { name: 'History' }));
  await fireEvent.click(await screen.findByText('Lisbon'));
  expect((input as HTMLInputElement).value).toBe('Lisbon');
  expectFocusAround(await screen.findByText('No one matches'));
  expect(screen.queryByRole('dialog')).toBeNull();
});

it.each([[1, 1, '1 match'], [12, 12, '12 matches'], [30, 1501, '30 of 1,501 matches']] as const)(
  'announces the count for %i of %i people', async (count, total, label) => {
    show('Lisbon', async () => answer(count, total));
    expect((await screen.findByText(label)).getAttribute('role')).toBe('status');
  },
);

it('shows the interpretation, profile and matched words, and asks the suggested question', async () => {
  // "Alez" is one letter off a saved name. The server narrows only when more than 30 people match.
  const address = { field: 'address', label: 'Address', segments: [{ text: 'Lisbon', match: true }] };
  const { onAsk, rerender } = show('Alez in Lisbon', async () => Response.json({
    question: 'Alez in Lisbon', total: 31, understood: [{ kind: 'place', value: 'Lisbon' }],
    narrow: [{ facet: { kind: 'category', value: 'climbing' }, count: 12, question: 'category:"climbing" Alez in Lisbon' }],
    results: [
      {
        person: directoryPerson(7, { display_name: 'Alex', organizations: ['Example'], categories: ['Friends'] }),
        approximate: true, matched: [address, { field: 'name', label: 'Name', segments: [{ text: 'Alex', match: true }] }],
      },
      ...Array.from({ length: 29 }, (_, index) => (
        { person: directoryPerson(index + 100, { display_name: '' }), approximate: false, matched: [address] })),
    ],
  }));
  await screen.findByText('Place: Lisbon');
  const card = within(screen.getByRole('button', { name: /Alex/ }));
  for (const text of ['Example', 'Friends', 'Approximate', 'Address:', 'Name:']) expect(card.getByText(text)).toBeDefined();
  expect(card.getByText('Lisbon').tagName).toBe('MARK');
  const narrow = screen.getByRole('button', { name: 'Category: climbing 12' });
  narrow.focus();
  await fireEvent.click(narrow);
  expect(onAsk).toHaveBeenCalledWith('category:"climbing" Alez in Lisbon');
  await rerender({ question: 'category:"climbing" Alez in Lisbon' });
  expectFocusAround(screen.getByText('Searching your people…'));
});

it('ignores an older response even if it arrives after the empty answer', async () => {
  let finish!: (response: Response) => void;
  const pending = new Promise<Response>(resolve => { finish = resolve; });
  const fetchFn = vi.fn<typeof fetch>().mockReturnValueOnce(pending).mockResolvedValueOnce(
    Response.json({ question: 'Who am I overdue to contact?', general: 'overdue', results: [], total: 0 }),
  );
  const { rerender } = show('Lisbon', fetchFn);
  expect(screen.getByText('Searching your people…')).toBeDefined();
  await rerender({ question: 'Who am I overdue to contact?' });
  expect((fetchFn.mock.calls[0]![0] as Request).signal.aborted).toBe(true);
  await screen.findByText('No one matches');
  await act(async () => { finish(answer(1)); await new Promise(resolve => setTimeout(resolve, 0)); });
  expect(screen.getByText('Overdue to contact')).toBeDefined();
  expect(screen.getByText('Try fewer words, or ask about a place, an organization or a category.')).toBeDefined();
});

it('shows error details, retries without losing typed words and resubmits an unchanged question', async () => {
  const fetchFn = vi.fn<typeof fetch>()
    .mockResolvedValueOnce(Response.json({ message: 'Initial search failed' }, { status: 503 }))
    .mockResolvedValueOnce(Response.json({ message: 'Search unavailable' }, { status: 503 }))
    .mockResolvedValueOnce(answer(1)).mockResolvedValueOnce(answer(1)).mockResolvedValueOnce(answer(0));
  const { input, rerender, save } = show('Lisbon', fetchFn);
  await screen.findByText('Could not search');
  await fireEvent.click(screen.getByRole('button', { name: 'Ask' }));
  await screen.findByText('Could not search');
  expect(save).not.toHaveBeenCalled();
  await fireEvent.click(screen.getByText('Details'));
  expect(screen.getByText('Search unavailable')).toBeDefined();
  await fireEvent.input(input, { target: { value: 'dentists in Porto' } });
  const retry = screen.getByRole('button', { name: 'Try again' });
  retry.focus();
  await fireEvent.click(retry);
  expectFocusAround(await screen.findByText('1 match'));
  expect((input as HTMLInputElement).value).toBe('dentists in Porto');
  // A new question from the address still replaces the box.
  await rerender({ question: 'Porto' });
  expect((input as HTMLInputElement).value).toBe('Porto');
  await screen.findByText('1 match');
  await fireEvent.click(screen.getByRole('button', { name: 'Ask' }));
  await screen.findByText('No one matches');
});

it('moves focus among cards and opens the selected person', async () => {
  const { onOpenPerson } = show('Lisbon', async () => answer(3));
  const cards = await screen.findAllByRole('button', { name: /^Person / });
  cards[0]!.focus();
  for (const [key, index] of [['ArrowDown', 1], ['ArrowUp', 0], ['End', 2], ['Home', 0]] as const) {
    await fireEvent.keyDown(document.activeElement!, { key });
    expect(document.activeElement).toBe(cards[index]);
  }
  await fireEvent.click(cards[0]!);
  expect(onOpenPerson).toHaveBeenCalledWith(1);
});

it.each(['escape', 'empty escape'])('clears the committed answer with %s', async mode => {
  const { input, onAsk } = show('Lisbon', async () => answer(1));
  await screen.findByText('1 match');
  if (mode === 'empty escape') await fireEvent.input(input, { target: { value: '' } });
  await fireEvent.keyDown(input, { key: 'Escape' });
  expect(onAsk).toHaveBeenCalledExactlyOnceWith('');
});
