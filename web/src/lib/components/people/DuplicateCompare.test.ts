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
  await waitFor(() => expect(button('Merge into Ada Example (p7@example.com)').disabled).toBe(false));

  expect(screen.getByText('Same: name')).toBeDefined();
  expect(screen.getByRole('group', { name: 'Email, Ada Example (p7@example.com)' }).textContent).toContain('ada@work.example.com');
  const keep = screen.getByRole<HTMLInputElement>('radio', { name: 'Ada Example (p7@example.com)' });
  expect(keep.checked).toBe(true);
  expect(screen.getByText('Adds 1 linked contact.')).toBeDefined();

  await fireEvent.click(screen.getByRole('radio', { name: 'Ada Example (p9@example.com)' }));
  expect(screen.getByText('Adds 1 email and 1 linked contact.')).toBeDefined();
  expect(controller.keeperID).toBe(9);
  expect(button('Merge into Ada Example (p9@example.com)').textContent).toContain('p9@example.com');

  await fireEvent.click(screen.getAllByRole('button', { name: 'Ada Example' })[1]!);
  expect(onOpenPerson).toHaveBeenCalledWith(9);
});

it('keeps the other side and Keep separate when one profile fails, and retries', async () => {
  const failProfiles = new Set([9]);
  await open(savedPair(17, 7, 9), { failProfiles });
  await screen.findByText("These details couldn't load.");
  expect(screen.getByText('p7@example.com', { selector: '.cell span' })).toBeDefined();
  expect(button('Merge').disabled).toBe(true);
  expect(button('Keep separate').disabled).toBe(false);

  failProfiles.clear();
  await fireEvent.click(button('Retry'));
  await waitFor(() => expect(button('Merge into Person 7').disabled).toBe(false));
});

it('still merges when only the linked addresses fail', async () => {
  await open(savedPair(17, 7, 9), { failIdentities: new Set([9]) });
  await screen.findByText("Linked addresses couldn't load.");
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
