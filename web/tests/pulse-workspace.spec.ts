import { expect, test } from '@playwright/test';
import { exploreHistoryState } from './explore-state';
import { selectWorkspace } from './kit-ui';
import { installPulse } from './pulse-fixture';

test('opens a person from the keyboard and returns with Back', async ({ page }) => {
  await installPulse(page);
  await page.goto('/');
  await selectWorkspace(page, 'Pulse');
  const view = page.getByRole('main', { name: 'Pulse' });
  await expect(view.getByRole('heading', { name: 'Friday, January 1, 2027' })).toBeVisible();
  await expect(view.getByText('1 reminder overdue · 1 reminder due today · 2 people to catch up with · 2 dates this week')).toBeVisible();

  // Keys pressed on the sidebar button stay there; a click on the page hands them to the rows.
  await view.getByRole('heading', { name: 'Up next' }).click();
  // `j` passes the three reminder rows, not their buttons, before the first date.
  for (const name of [/^Open .*projector/, /^Open .*Send the deck/, /^Open .*venuebooking/, /^Open Morgan Sample/]) {
    await page.keyboard.press('j');
    await expect(view.getByRole('button', { name })).toBeFocused();
  }
  await page.keyboard.press('Enter');
  await expect(page.getByRole('main', { name: 'People' })).toBeVisible();
  expect(await exploreHistoryState(page)).toMatchObject({ workspace: 'relationships', directoryPersonID: 9 });

  await page.goBack();
  await expect(view.getByRole('button', { name: /Open Morgan Sample/ })).toBeVisible();
  expect(await exploreHistoryState(page)).toMatchObject({ workspace: 'pulse' });
});

test('finishes a reminder with d and brings it back with Undo', async ({ page }) => {
  await installPulse(page);
  await page.goto('/?workspace=pulse');
  const view = page.getByRole('main', { name: 'Pulse' });
  const deck = view.getByRole('button', { name: 'Open Ada Example, Send the deck, Today' });
  await deck.focus();
  await page.keyboard.press('d');
  await expect(page.getByText('Marked “Send the deck” done')).toBeVisible();
  await expect(deck).toHaveCount(0);
  // The global `d` reviews a deletion; on a reminder row it only finishes the reminder.
  await expect(page.getByRole('dialog')).toHaveCount(0);
  await page.getByRole('button', { name: 'Undo' }).click();
  await expect(deck).toBeFocused();
});

test('fits a phone viewport without sideways scrolling', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await installPulse(page);
  await page.goto('/?workspace=pulse');
  const view = page.getByRole('main', { name: 'Pulse' });
  await expect(view.getByRole('button', { name: /Maximilianbartholomew/ })).toBeVisible();
  const overflow = await view.evaluate((root) =>
    [document.documentElement, root, ...root.querySelectorAll<HTMLElement>('.body, .content, li')]
      .map((element) => element.scrollWidth - element.clientWidth));
  expect(Math.max(...overflow)).toBeLessThanOrEqual(0);
});
