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
  await expect(view.getByText('2 overdue · 2 dates this week · 2 days in a row')).toBeVisible();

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

test('opens People filtered from a legend name and returns with Back', async ({ page }) => {
  await installPulse(page);
  // The leftover filter shows that the legend opens People through cadenceDestination.
  await page.goto('/?explore=' + encodeURIComponent(JSON.stringify({ workspace: 'pulse', directoryOrganization: 'Example Org' })));
  const view = page.getByRole('main', { name: 'Pulse' });
  const ranked = page.waitForRequest('**/api/v1/relationships');
  await view.getByRole('button', { name: /Within cadence/ }).click();
  expect((await ranked).postDataJSON()).toMatchObject({ cadence: 'ok', show_all: true });
  await expect(page.getByRole('main', { name: 'People' })).toBeVisible();
  expect(await exploreHistoryState(page)).toMatchObject({ directoryOrganization: '' });
  await page.goBack();
  await expect(view.getByRole('heading', { name: 'Keeping up' })).toBeVisible();
});

test('opens a meeting as its message and returns with Back', async ({ page }) => {
  await installPulse(page);
  await page.goto('/?workspace=pulse');
  const view = page.getByRole('main', { name: 'Pulse' });
  await view.getByRole('link', { name: 'Harbor survey planning' }).click();
  await expect(page.getByText('Calendar event · Jan 1')).toBeVisible();
  expect(await exploreHistoryState(page)).toMatchObject({ workspace: 'everything', selectedRow: 'recording:21' });
  await page.goBack();
  await expect(view.getByRole('link', { name: 'Harbor survey planning' })).toBeVisible();
});

test('keeps Pulse row keys out of the activity grid', async ({ page }) => {
  await installPulse(page);
  await page.goto('/?workspace=pulse');
  const view = page.getByRole('main', { name: 'Pulse' });
  const day = (name: string) => view.getByRole('button', { name, exact: true });
  await day('Thu, Dec 31: 1 email').focus();
  await page.keyboard.press('ArrowUp');
  await expect(day('Wed, Dec 30: 2 emails, 3 chat messages, 1 meeting')).toBeFocused();
  // Row keys stay with Up next.
  await page.keyboard.press('j');
  await expect(day('Wed, Dec 30: 2 emails, 3 chat messages, 1 meeting')).toBeFocused();
});

test('puts the cards beside Up next on a wide screen', async ({ page }) => {
  await installPulse(page);
  await page.goto('/?workspace=pulse');
  const view = page.getByRole('main', { name: 'Pulse' });
  const list = view.getByRole('heading', { name: 'Up next' });
  const activity = view.getByRole('heading', { name: 'Activity' });
  await expect(activity).toBeVisible();
  expect((await activity.boundingBox())!.x).toBeGreaterThan((await list.boundingBox())!.x + 300);
  await page.setViewportSize({ width: 800, height: 800 });
  await expect.poll(async () => (await activity.boundingBox())!.y - (await list.boundingBox())!.y).toBeGreaterThan(100);
});

test('fits a phone viewport without sideways scrolling', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await installPulse(page);
  await page.goto('/?workspace=pulse');
  const view = page.getByRole('main', { name: 'Pulse' });
  await expect(view.getByRole('button', { name: /Maximilianbartholomew/ })).toBeVisible();
  await expect(view.getByRole('link', { name: /Quarterlyharbor/ })).toBeVisible();
  const overflow = await view.evaluate((root) =>
    [document.documentElement, root, ...root.querySelectorAll<HTMLElement>('.body, .content, li, .kit-card, .kit-activity-grid')]
      .map((element) => element.scrollWidth - element.clientWidth));
  expect(Math.max(...overflow)).toBeLessThanOrEqual(0);
});
