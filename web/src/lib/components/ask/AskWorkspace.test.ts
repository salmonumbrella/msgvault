import { act, fireEvent, render, screen, within } from '@testing-library/svelte';
import { expect, it, vi } from 'vitest';
import { createAPIClient } from '../../api/client';
import { directoryPerson } from '../../directory/entity-data.test-support';
import AskWorkspace from './AskWorkspace.svelte';

function show(question: string, fetchFn: typeof fetch) {
  const onAsk = vi.fn();
  const onOpenPerson = vi.fn();
  const view = render(AskWorkspace, { client: createAPIClient(fetchFn), question, onAsk, onOpenPerson });
  const input = screen.getByRole('searchbox', { name: 'Ask about your people' });
  return { ...view, onAsk, onOpenPerson, input };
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
  const fetchFn = vi.fn<typeof fetch>(async () => answer(0));
  const { input, onAsk, rerender } = show('', fetchFn);
  for (const question of ['ab', '😀a']) {
    await fireEvent.input(input, { target: { value: ` ${question} ` } });
    await fireEvent.click(screen.getByRole('button', { name: 'Ask' }));
    expect(onAsk).toHaveBeenLastCalledWith(question);
    await rerender({ question });
    expect(screen.getByText('Type 3 or more letters to ask')).toBeDefined();
  }
  expect(fetchFn).not.toHaveBeenCalled();
  // The page has no length cap of its own: the server rejects a long question.
  fetchFn.mockResolvedValueOnce(Response.json(
    { error: 'invalid_question', message: 'Enter a question of up to 500 characters' }, { status: 400 },
  ));
  const question = 'a'.repeat(600);
  await rerender({ question });
  await screen.findByText('Could not search');
  expect(await (fetchFn.mock.calls[0]![0] as Request).json()).toEqual({ question });
});

it.each([[1, 1, '1 match'], [12, 12, '12 matches'], [30, 1501, '30 of 1,501 matches']] as const)(
  'announces the count for %i of %i people', async (count, total, label) => {
    show('Lisbon', async () => answer(count, total));
    expect((await screen.findByText(label)).getAttribute('role')).toBe('status');
  },
);

it('shows the interpretation, profile and matched words, and asks the suggested question', async () => {
  const { onAsk, rerender } = show('Lisbon', async () => Response.json({
    question: 'Lisbon', total: 1, understood: [{ kind: 'place', value: 'Lisbon' }],
    narrow: [{ facet: { kind: 'category', value: 'climbing' }, count: 1, question: 'Lisbon category:climbing' }],
    results: [{
      person: directoryPerson(7, { display_name: 'Alex', organizations: ['Example'], categories: ['Friends'] }),
      approximate: true, matched: [{ field: 'address', label: 'Address', segments: [{ text: 'Lisbon', match: true }] }],
    }],
  }));
  await screen.findByText('Place: Lisbon');
  const card = within(screen.getByRole('button', { name: /Alex/ }));
  for (const text of ['Example', 'Friends', 'Approximate', 'Address:']) expect(card.getByText(text)).toBeDefined();
  expect(card.getByText('Lisbon').tagName).toBe('MARK');
  const narrow = screen.getByRole('button', { name: 'Category: climbing 1' });
  narrow.focus();
  await fireEvent.click(narrow);
  expect(onAsk).toHaveBeenCalledWith('Lisbon category:climbing');
  await rerender({ question: 'Lisbon category:climbing' });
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

it('shows error details, retries and resubmits an unchanged question', async () => {
  const fetchFn = vi.fn<typeof fetch>()
    .mockResolvedValueOnce(Response.json({ message: 'Search unavailable' }, { status: 503 }))
    .mockResolvedValueOnce(answer(1)).mockResolvedValueOnce(answer(0));
  show('Lisbon', fetchFn);
  await screen.findByText('Could not search');
  await fireEvent.click(screen.getByText('Details'));
  expect(screen.getByText('Search unavailable')).toBeDefined();
  const retry = screen.getByRole('button', { name: 'Try again' });
  retry.focus();
  await fireEvent.click(retry);
  expectFocusAround(await screen.findByText('1 match'));
  await fireEvent.click(screen.getByRole('button', { name: 'Ask' }));
  await screen.findByText('No one matches');
});

it('keeps words typed since a failure when trying again', async () => {
  const fetchFn = vi.fn<typeof fetch>()
    .mockResolvedValueOnce(Response.json({ message: 'Search unavailable' }, { status: 503 }))
    .mockResolvedValueOnce(answer(1)).mockResolvedValueOnce(answer(0));
  const { input, rerender } = show('Lisbon', fetchFn);
  await screen.findByText('Could not search');
  await fireEvent.input(input, { target: { value: 'dentists in Porto' } });
  await fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
  await screen.findByText('1 match');
  expect((input as HTMLInputElement).value).toBe('dentists in Porto');
  // A new question from the address still replaces the box.
  await rerender({ question: 'Porto' });
  expect((input as HTMLInputElement).value).toBe('Porto');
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

it.each(['escape', 'empty escape', 'clear'])('clears the committed answer with %s', async mode => {
  const { input, onAsk } = show('Lisbon', async () => answer(1));
  await screen.findByText('1 match');
  if (mode === 'empty escape') await fireEvent.input(input, { target: { value: '' } });
  if (mode === 'clear') await fireEvent.click(screen.getByRole('button', { name: 'Clear search' }));
  else await fireEvent.keyDown(input, { key: 'Escape' });
  expect(onAsk).toHaveBeenCalledExactlyOnceWith('');
});
