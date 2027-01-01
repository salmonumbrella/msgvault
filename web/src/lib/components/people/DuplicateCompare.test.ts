import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, expect, it, vi } from 'vitest';
import type { IdentityMatchCandidate } from '../../api/generated/models';
import type { DirectoryReviewController } from '../../directory/review-controller.svelte';
import DuplicateCompare from './DuplicateCompare.svelte';
import { duplicateArchive, savedPair, type Archive } from './duplicates.test-support';

let controller: DirectoryReviewController;
afterEach(() => controller.destroy());

async function open(row: IdentityMatchCandidate, extra: Omit<Archive, 'rows'> = {}) {
  const archive = duplicateArchive({ rows: [row], ...extra });
  controller = archive.controller;
  await controller.loadIdentityPage();
  controller.requestSummaries();
  void controller.openPair(controller.rows[0]);
  const onOpenPerson = vi.fn();
  render(DuplicateCompare, { controller, candidate: controller.rows[0]!, narrow: false, onOpenPerson, onBack: vi.fn() });
  return { ...archive, onOpenPerson };
}

const button = (name: string | RegExp) => screen.getByRole<HTMLButtonElement>('button', { name });

it('folds equal rows and lets the choice of keeper change the preview', async () => {
  const { onOpenPerson } = await open(savedPair(17, 7, 9), {
    names: { 7: 'Ada Example', 9: 'Ada Example' }, emails: { 7: ['ada@example.com', 'ada@work.example.com'], 9: ['ada@example.com'] },
  });
  expect(screen.getByText('Loading both people…')).toBeDefined();
  expect(button('Merge').disabled).toBe(true);
  await waitFor(() => expect(button('Merge into Ada Example (Person 7, p7@example.com)').disabled).toBe(false));

  expect(screen.getByText('Same: name')).toBeDefined();
  expect(screen.getByRole('group', { name: 'Email, Ada Example (Person 7, p7@example.com)' }).textContent).toContain('ada@work.example.com');
  const keep = screen.getByRole<HTMLInputElement>('radio', { name: 'Ada Example (Person 7, p7@example.com)' });
  expect(keep.checked).toBe(true);
  expect(screen.getByText('Adds 1 linked contact.')).toBeDefined();

  await fireEvent.click(screen.getByRole('radio', { name: 'Ada Example (Person 9, p9@example.com)' }));
  expect(screen.getByText('Adds 1 email and 1 linked contact.')).toBeDefined();
  expect(controller.keeperID).toBe(9);
  expect(button('Merge into Ada Example (Person 9, p9@example.com)').textContent).toContain('Person 9');

  await fireEvent.click(screen.getAllByRole('button', { name: 'Ada Example' })[1]!);
  expect(onOpenPerson).toHaveBeenCalledWith(9);
});

it.each([
  { shared: 'ada@example.com', tell: (id: number) => `Person ${id}, ada@example.com` },
  { shared: '', tell: (id: number) => `Person ${id}` },
])('tells apart two people who share a name and the detail "$shared"', async ({ shared, tell }) => {
  const row = savedPair(17, 7, 9);
  row.review!.left = { name: 'Ada Example', detail: shared };
  row.review!.right = { name: 'Ada Example', detail: shared };
  await open(row, { names: { 7: 'Ada Example', 9: 'Ada Example' }, emails: { 7: ['ada@example.com'], 9: ['ada@example.com'] } });

  await waitFor(() => expect(button(`Merge into Ada Example (${tell(7)})`).disabled).toBe(false));
  await fireEvent.click(screen.getByRole('radio', { name: `Ada Example (${tell(9)})` }));
  expect(button(`Merge into Ada Example (${tell(9)})`).disabled).toBe(false);
});

const senders = (left: number, right: number): IdentityMatchCandidate => ({
  ...savedPair(17, 7, 9), left_kind: 'participant', left_id: 5, right_kind: 'participant', right_id: 6,
  left_person: { person_id: left, revision: 2 }, right_person: { person_id: right, revision: 2 },
});

it.each([
  { pair: 'two saved people', row: savedPair(17, 7, 9), dropped: true },
  { pair: 'senders on two saved people', row: senders(7, 9), dropped: true },
  { pair: 'senders on one saved person', row: { ...senders(7, 7), actionable: true, blocker: undefined }, dropped: false },
])('warns that notes need Keep separate only where Merge drops them: $pair', async ({ row, dropped }) => {
  await open(row);
  await waitFor(() => expect(button(/^Merge/).disabled).toBe(false));
  expect(screen.queryByText('Notes are saved only with Keep separate.') !== null).toBe(dropped);
});

it('shows activity for both saved senders', async () => {
  await open(senders(7, 9));
  await waitFor(() => expect(screen.queryAllByText(/^3 messages, last .+, across all linked contacts$/)).toHaveLength(2));
});

it('says an open pair is already one person, and what each choice then does', async () => {
  const { requests } = await open({ ...senders(7, 7), actionable: true, blocker: undefined });
  expect(await screen.findByText(
    'Both already belong to Person 7. Merge only records the pair, linking the two senders. Keep separate adds no link; both stay with Person 7.',
  )).toBeDefined();
  expect(requests.filter(r => r.url.includes('/people/7/'))).toHaveLength(2);
});

it.each(['failProfiles', 'failIdentities'])('keeps Keep separate available and retries %s', async failure => {
  const failures = new Set([9]);
  await open(savedPair(17, 7, 9), { [failure]: failures });
  await screen.findByText("These details couldn't load.");
  expect(screen.getByText('p7@example.com', { selector: '.cell span' })).toBeDefined();
  expect(button('Merge').disabled).toBe(true);
  expect(button('Keep separate').disabled).toBe(false);

  failures.clear();
  await fireEvent.click(button('Retry'));
  await waitFor(() => expect(button('Merge into Person 7').disabled).toBe(false));
});

it('shows an unsaved sender beside an address-book card and says why it cannot merge', async () => {
  const row: IdentityMatchCandidate = {
    ...savedPair(17, 7, 9), left_kind: 'participant', left_id: 5, right_kind: 'carddav_resource', right_id: 6,
    actionable: false, blocker: 'endpoint_unsupported', normalized_value: 'sender5@example.com', review: undefined,
  };
  const { requests } = await open(row);
  await screen.findByText(/^3 messages, last .+, across all linked contacts$/);
  expect(screen.getByText('Address-book contact', { selector: 'span.name' })).toBeDefined();
  expect(screen.getByText("These two can't be merged here. You can still keep them separate.")).toBeDefined();
  expect(button('Merge').disabled).toBe(true);
  expect(button('Keep separate').disabled).toBe(false);
  expect(screen.queryByRole('radio')).toBeNull();
  expect(requests.map(request => new URL(request.url).pathname).filter(path => path.includes('/people/'))).toEqual([]);
});
