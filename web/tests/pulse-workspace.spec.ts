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
  await expect(view.getByText('2 people to catch up with · 2 dates this week')).toBeVisible();

  // Keys pressed on the sidebar button stay there; a click on the page hands them to the rows.
  await view.getByRole('heading', { name: 'Up next' }).click();
  await page.keyboard.press('j');
  await expect(view.getByRole('button', { name: /Open Morgan Sample/ })).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(page.getByRole('main', { name: 'People' })).toBeVisible();
  expect(await exploreHistoryState(page)).toMatchObject({ workspace: 'relationships', directoryPersonID: 9 });

  await page.goBack();
  await expect(view.getByRole('button', { name: /Open Morgan Sample/ })).toBeVisible();
  expect(await exploreHistoryState(page)).toMatchObject({ workspace: 'pulse' });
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
