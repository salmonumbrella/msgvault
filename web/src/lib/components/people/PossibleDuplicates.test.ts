import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { tick } from 'svelte';
import { afterEach, expect, it, vi } from 'vitest';
import type { IdentityMatchCandidate } from '../../api/generated/models';
import type { DirectoryReviewController } from '../../directory/review-controller.svelte';
import PossibleDuplicates from './PossibleDuplicates.svelte';
import { duplicateArchive, savedPair, type Archive } from './duplicates.test-support';

let controller: DirectoryReviewController;
afterEach(() => controller.destroy());

// The server orders by kind of match, not by level.
const mixed = () => [savedPair(1, 11, 12, 'likely'), savedPair(2, 21, 22), savedPair(3, 31, 32, 'very_likely')];

async function show(rows: IdentityMatchCandidate[], options: Omit<Archive, 'rows'> & { narrow?: boolean; offset?: number } = {}) {
  const { narrow = false, offset = 0, ...extra } = options;
  const archive = duplicateArchive({ rows, ...extra });
  controller = archive.controller;
  await controller.loadIdentityPage(offset);
  render(PossibleDuplicates, { controller, narrow, onOpenPerson: vi.fn() });
  return archive;
}

const open = () => controller.selected?.id;
const heading = () => document.querySelector<HTMLElement>('[data-pair-heading]');
const merge = () => document.querySelector<HTMLButtonElement>('.compare .merge button')!;
const posts = (requests: Request[]) => requests.filter(request => request.method === 'POST');

it('groups pairs by level with their reasons and opens the first beside the list', async () => {
  const rows = mixed();
  rows[1]!.review!.cautions = ['First names differ: Ada and Ben', 'A shared inbox'];
  const { requests } = await show(rows);
  expect(screen.getAllByRole('heading', { level: 2 }).filter(h => !h.matches('[data-pair-heading]')).map(h => h.textContent))
    .toEqual(['Very likely (1)', 'Likely (1)', 'Check carefully (1)']);
  const row = within(document.querySelector<HTMLElement>('[data-row="2"]')!);
  expect(row.getByText('Person 21')).toBeDefined();
  expect(row.getByText('Same name')).toBeDefined();
  expect(row.getByText('First names differ: Ada and Ben · A shared inbox')).toBeDefined();
  await waitFor(() => expect(merge().textContent).toContain('Merge into Person 31'));
  // Only the open pair loads its profiles.
  expect(requests.filter(request => request.url.includes('/people/'))).toHaveLength(4);
  expect(screen.queryByRole('navigation', { name: 'Duplicate pages' })).toBeNull();
});

it('moves in the order shown and stops at either end until Next', async () => {
  const rows = [...Array.from({ length: 10 }, (_, index) => savedPair(index + 1, index * 2 + 1, index * 2 + 2, index === 9 ? 'very_likely' : 'check_carefully')), savedPair(11, 91, 92)];
  const { requests } = await show(rows);
  expect(screen.getByRole('heading', { name: 'Check carefully (9 on this page)' })).toBeDefined();
  expect(open()).toBe(10);
  await controller.move(1);
  expect(open()).toBe(1);
  await controller.move(-1);
  await controller.move(-1);
  expect(open(), 'the real start').toBe(10);
  controller.pressSeparate();
  for (let step = 0; step < 9; step++) await controller.move(1);
  expect(open()).toBe(9);
  expect(posts(requests)).toHaveLength(0);
  await fireEvent.click(screen.getByRole('button', { name: 'Next' }));
  await waitFor(() => expect(open()).toBe(11));
  expect(posts(requests)).toHaveLength(1);
});

it('stops at the previous page boundary and preserves Undo until Previous', async () => {
  const rows = Array.from({ length: 11 }, (_, index) => savedPair(index + 1, index * 2 + 1, index * 2 + 2));
  const { requests } = await show(rows, { offset: 10 });
  await controller.move(-1);
  expect(open()).toBe(11);
  controller.pressSeparate();
  expect(await screen.findByText('No more pairs on this page')).toBeDefined();
  expect(posts(requests)).toHaveLength(0);
  await fireEvent.click(screen.getByRole('button', { name: 'Previous' }));
  await waitFor(() => expect(open()).toBe(1));
  expect(posts(requests).map(request => new URL(request.url).pathname)).toEqual(['/api/v1/identity/match-candidates/11/review/reject']);
});

it('arms the merge on Check carefully, and another pair or keeper disarms it', async () => {
  await show([savedPair(1, 11, 12), savedPair(2, 21, 22)]);
  await waitFor(() => expect(merge().disabled).toBe(false));
  expect(merge().className).toContain('kit-button--outline');

  controller.pressMerge();
  expect(await screen.findByText('Check the differences, then press L again or Enter')).toBeDefined();
  await waitFor(() => expect(document.activeElement).toBe(merge()));
  expect(controller.pending).toBeUndefined();

  controller.chooseKeeper(12);
  expect(controller.armed).toBe(false);
  controller.pressMerge();
  await controller.move(1);
  await waitFor(() => expect(merge().textContent).toContain('Merge into Person 21'));
  expect(controller.armed).toBe(false);

  controller.pressMerge();
  controller.pressMerge();
  await waitFor(() => expect(controller.pending?.merge?.survivor.person.id).toBe(21));
});

it.each([['back on Merge', false], ['where the user moved it', true]])('after a save disables an armed Merge, leaves focus %s', async (_, moved) => {
  let answer!: () => void;
  await show([savedPair(1, 11, 12), savedPair(2, 21, 22)], { holdDecisions: new Promise<void>(resolve => { answer = resolve; }) });
  await waitFor(() => expect(merge().disabled).toBe(false));
  controller.pressSeparate();
  await waitFor(() => expect(controller.canMerge).toBe(true));
  await tick();
  controller.pressMerge();
  await waitFor(() => expect(document.activeElement).toBe(merge()));

  const saved = controller.settleDecision();
  await tick();
  expect(merge().disabled).toBe(true);
  // A browser drops a disabled button's focus; jsdom keeps it.
  const away = document.body.appendChild(document.createElement('input'));
  away.focus();
  away.remove();
  if (moved) heading()!.focus();
  answer();
  await saved;

  await waitFor(() => expect(merge().disabled).toBe(false));
  await tick();
  expect(controller.armed).toBe(true);
  expect(document.activeElement).toBe(moved ? heading() : merge());
});

it('merges a Likely pair at once and only after it has loaded', async () => {
  await show([savedPair(1, 11, 12, 'likely')]);
  controller.pressMerge();
  expect(controller.pending, 'nothing before the comparison is on screen').toBeUndefined();
  await waitFor(() => expect(merge().disabled).toBe(false));
  expect(merge().className).toContain('kit-button--solid');
  controller.pressMerge();
  await waitFor(() => expect(controller.pending?.candidate.id).toBe(1));
});

it('opens the next pair after a decision, else the previous, and focuses its heading', async () => {
  await show([savedPair(1, 11, 12), savedPair(2, 21, 22), savedPair(3, 31, 32)]);
  await controller.move(1);
  await fireEvent.click(screen.getByRole('button', { name: 'Keep separate' }));
  await waitFor(() => expect(document.activeElement).toBe(heading()));
  expect(open()).toBe(3);

  controller.pressSeparate();
  await waitFor(() => expect(open()).toBe(1));

  controller.undoDecision();
  await waitFor(() => expect(document.activeElement).toBe(heading()));
  expect(open()).toBe(3);
});

it.each(['Keep separate', 'Merge'])('decides one pair when %s is double-clicked, and another on a later click', async action => {
  const { requests } = await show([savedPair(1, 11, 12, 'likely'), savedPair(2, 21, 22, 'likely'), savedPair(3, 31, 32, 'likely')]);
  const decide = () => action === 'Merge' ? merge() : screen.getByRole<HTMLButtonElement>('button', { name: action });
  await waitFor(() => expect(merge().disabled).toBe(false));
  await fireEvent.click(decide(), { detail: 1 });
  // The next pair's button is already under the pointer for the second click.
  await waitFor(() => expect(merge().textContent).toContain('Merge into Person 21'));
  await fireEvent.click(decide(), { detail: 2 });
  expect(controller.pending?.candidate.id).toBe(1);
  expect(open()).toBe(2);
  expect(posts(requests)).toHaveLength(0);

  await fireEvent.click(decide(), { detail: 1 });
  await waitFor(() => expect(controller.pending?.candidate.id).toBe(2));
  expect(posts(requests).length).toBeGreaterThan(0);
});

it('opens the first pair on a phone, and Back to list stays there through a reload', async () => {
  const archive = duplicateArchive({ rows: mixed() });
  controller = archive.controller;
  controller.applyURLState({ identityState: 'candidate' });
  render(PossibleDuplicates, { controller, narrow: true, onOpenPerson: vi.fn() });

  await fireEvent.click(await screen.findByRole('button', { name: 'Back to list' }));
  await waitFor(() => expect(document.activeElement).toBe(document.querySelector('[data-row="3"]')));
  await controller.loadIdentityPage();
  expect(open()).toBeUndefined();
  controller.pressMerge();
  controller.pressSeparate();
  expect(controller.pending).toBeUndefined();

  await fireEvent.click(document.querySelector<HTMLElement>('[data-row="1"]')!);
  await waitFor(() => expect(document.activeElement).toBe(heading()));
  expect(screen.queryByRole('radiogroup', { name: 'Show' })).toBeNull();
  expect(posts(archive.requests)).toHaveLength(0);
});

it('keeps History read-only, without levels, keeper or preview', async () => {
  const rows = [
    { ...savedPair(1, 11, 12), state: 'rejected', blocker: undefined },
    { ...savedPair(2, 7, 9), state: 'rejected', left_kind: 'participant', left_id: 5, right_kind: 'participant', right_id: 6,
      left_person: { person_id: 7, revision: 2 }, right_person: { person_id: 9, revision: 2 } },
  ];
  await show(rows, { failProfiles: new Set([12]) });
  void controller.setIdentityState('accepted');
  await screen.findByText('These details are unavailable.');
  expect(screen.queryByRole('heading', { name: /\(\d/ })).toBeNull();
  expect(screen.getAllByText(/^Kept separate ·/).length).toBeGreaterThan(0);
  for (const name of [/Keep separate/, /^Merge/, 'Retry']) expect(screen.queryByRole('button', { name })).toBeNull();
  await fireEvent.click(document.querySelector<HTMLElement>('[data-row="2"]')!);
  await waitFor(() => expect(controller.merge).toBeDefined());
  expect(screen.queryByRole('radiogroup', { name: 'Person to keep' })).toBeNull();
  expect(screen.queryByRole('button', { name: /^Merge/ })).toBeNull();
  expect(screen.queryByText('After the merge')).toBeNull();
});

it.each([
  { failure: 'queue', message: 'Queue unavailable', action: 'Retry' },
  { failure: 'page', message: 'Queue refresh failed', action: 'Retry page' },
])('displays the $failure error and wires $action', async ({ failure, message, action }) => {
  await show(failure === 'page' ? mixed() : []);
  if (failure === 'queue') controller.error = message;
  else controller.pageError = message;
  const retry = vi.spyOn(controller, 'retryPage').mockResolvedValue();
  await tick();
  if (failure === 'page') expect(screen.getByRole('alert').textContent).toContain(message);
  else expect(screen.getByText(message)).toBeDefined();
  await fireEvent.click(screen.getByRole('button', { name: action }));
  expect(retry).toHaveBeenCalledOnce();
});

it('keeps a queued decision failure visible after switching to History', async () => {
  const { requests } = await show([savedPair(17, 7, 9)], { failDecisions: true });
  controller.setDecisionDraft(17, 'Keep this note for retry');
  await controller.queueDecision(controller.rows[0]!, 'reject');
  await fireEvent.click(screen.getByRole('radio', { name: 'History' }));
  await waitFor(() => expect(posts(requests)).toHaveLength(1));
  expect(await posts(requests)[0]!.json()).toEqual({ review_token: 'review-17', notes: 'Keep this note for retry' });
  await screen.findByText('Nothing decided yet');
  await waitFor(() => expect(screen.getByRole('alert').textContent).toBe('Decision unavailable. Try again.'));
  await fireEvent.click(screen.getByRole('radio', { name: 'To review' }));
  await screen.findByRole('button', { name: 'Keep separate' });
  expect(screen.getByRole('textbox', { name: /Decision notes/, hidden: true })).toHaveProperty('value', 'Keep this note for retry');
});
