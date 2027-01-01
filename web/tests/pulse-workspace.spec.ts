import { expect, test } from '@playwright/test';
import { overduePerson } from '../src/lib/directory/entity-data.test-support';
import { exploreHistoryState } from './explore-state';
import { selectWorkspace } from './kit-ui';
import { installPulse, pulse } from './pulse-fixture';

test('opens a person from the keyboard and returns with Back', async ({ page }) => {
  await installPulse(page);
  // Catch up has a second page, which fails the first time it is asked for.
  await page.route('**/api/v1/pulse', (route) => route.fulfill({ json: { ...pulse, people_next_cursor: 'next' } }));
  let pages = 0;
  await page.route((url) => url.searchParams.has('cursor'), (route) => route.fulfill(++pages === 1
    ? { status: 503, json: { error: 'unavailable' } }
    : { json: { people: [overduePerson(11, 'Robin Example', 5)] } }));
  await page.goto('/');
  await selectWorkspace(page, 'Pulse');
  const view = page.getByRole('main', { name: 'Pulse' });
  await expect(view.getByRole('heading', { name: 'Friday, January 1, 2027' })).toBeVisible();
  await expect(view.getByText('2 overdue · 2 dates this week')).toBeVisible();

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

  // Load more goes with a failed page and with the last one; focus stays on the last person shown.
  const last = view.getByRole('button', { name: /Open Maximilian/ });
  const more = view.getByRole('button', { name: 'Load more' });
  await more.focus();
  await page.keyboard.press('Enter');
  await expect(view.getByText('Could not load more people')).toBeVisible();
  await expect(last).toBeFocused();

  await view.getByRole('button', { name: 'Try again' }).click();
  await more.focus();
  await page.keyboard.press('Enter');
  await expect(view.getByRole('button', { name: /Open Robin/ })).toBeVisible();
  await expect(last).toBeFocused();
  await page.keyboard.press('j');
  await expect(view.getByRole('button', { name: /Open Robin/ })).toBeFocused();
});

test('fits a phone viewport without sideways scrolling', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await installPulse(page);
  await page.goto('/?workspace=pulse');
  const view = page.getByRole('main', { name: 'Pulse' });
  await expect(view.getByRole('button', { name: /Maximilian-Bartholomew/ })).toBeVisible();
  const overflow = await view.evaluate((root) =>
    [document.documentElement, root, ...root.querySelectorAll<HTMLElement>('.body, .content, li')]
      .map((element) => element.scrollWidth - element.clientWidth));
  expect(Math.max(...overflow)).toBeLessThanOrEqual(0);
});
