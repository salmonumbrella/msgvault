import AxeBuilder from '@axe-core/playwright';
import { expect, test, type Page } from '@playwright/test';
import { exploreHistoryState } from './explore-state';
import { setKitTheme, stubOperationStatus } from './kit-ui';

const lisbon = { longitude: -9.1393, latitude: 38.7223, address: '', matched_place: 'Lisbon, Portugal', pin_source: 'town_center' };
const people = [
  { id: 1, display_name: 'Ana Example', organizations: ['Harbour Labs'], ...lisbon },
  { id: 2, display_name: 'Bo Sample', organizations: [], days_overdue: 12, ...lisbon },
  { id: 3, display_name: 'Cy Placeholder', organizations: [], ...lisbon },
  { id: 4, display_name: 'Dee Madeup', organizations: [], longitude: -9.3817, latitude: 38.8029, address: '1 Example Road, Sintra', pin_source: 'saved_point' },
  { id: 5, display_name: 'Eli Fictive', organizations: [], longitude: -3.7038, latitude: 40.4168, address: '2 Example Road, Madrid', pin_source: 'saved_point' },
];

// The map must work from the app's own files, under the daemon's content policy.
let problems: string[] = [];

test.beforeEach(async ({ page, baseURL }) => {
  problems = [];
  const origin = new URL(baseURL!).origin;
  page.on('request', (request) => {
    const url = new URL(request.url());
    if (url.protocol.startsWith('http') && url.origin !== origin) problems.push(request.url());
  });
  page.on('console', (message) => {
    if (message.text().includes('Content Security Policy')) problems.push(message.text());
  });
  page.on('pageerror', (error) => problems.push(error.message));
  // Opening a person leaves Map for pages these fixtures don't fill.
  await page.route('**/api/v1/**', (route) => route.fulfill({ status: 404, json: { message: 'Not in this fixture.' } }));
  await page.route('**/api/session', (route) => route.fulfill({ json: { auth_mode: 'loopback', https: false, plain_http_warning: false } }));
  await page.route('**/api/v1/sources/status', (route) => route.fulfill({ json: { sources: [] } }));
  await page.route('**/api/v1/saved-views', (route) => route.fulfill({ json: { saved_views: [] } }));
  await page.route('**/api/v1/explore', (route) => route.fulfill({ json: { rows: [], total_count: 0, cache_revision: 'map', search_provenance: {} } }));
  await stubOperationStatus(page);
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people } }));
});

test.afterEach(() => expect(problems).toEqual([]));

const map = (page: Page) => page.getByRole('main', { name: 'Map' });
const pin = (page: Page, name: string) => map(page).getByRole('button', { name, exact: true });
const card = (page: Page) => page.locator('.map-popup');
const status = (page: Page) => map(page).getByRole('status').first();

const savedZoom = (page: Page) => page.evaluate(() => (JSON.parse(localStorage.getItem('msgvault.map.view')!) as number[])[2]!);

async function openMap(page: Page, query = ''): Promise<void> {
  await page.goto(`/?workspace=map${query}`);
  await expect(status(page)).toHaveText(/in view, of \d+ on the map|can't draw/);
}

async function expectCardInside(page: Page): Promise<void> {
  const bounds = (await page.getByRole('region', { name: 'World map' }).boundingBox())!;
  await expect.poll(async () => {
    const shown = (await card(page).boundingBox())!;
    return shown.x >= bounds.x && shown.y >= bounds.y
      && shown.x + shown.width <= bounds.x + bounds.width && shown.y + shown.height <= bounds.y + bounds.height;
  }).toBe(true);
}

test('zooms into a group and lists people who share a place', async ({ page }) => {
  // Counts the times the map's worker is handed people.
  await page.addInitScript(() => {
    const post = Worker.prototype.postMessage as (this: Worker, ...args: unknown[]) => void;
    Worker.prototype.postMessage = function (this: Worker, ...args: unknown[]) {
      const { type, data } = args[0] as { type?: string; data?: { source?: string; data?: { features?: unknown[] } } };
      if (type === 'LD' && data?.source === 'people' && data.data?.features?.length) {
        document.documentElement.dataset.submitted = `${Number(document.documentElement.dataset.submitted ?? 0) + 1}`;
      }
      post.apply(this, args);
    } as typeof Worker.prototype.postMessage;
  });
  await openMap(page);
  await expect(status(page)).toHaveText('5 in view, of 5 on the map');
  await expect(pin(page, '4 people, zoom in')).toBeVisible();
  await expect(page.locator('html')).toHaveAttribute('data-submitted', '1');

  await pin(page, '4 people, zoom in').click();
  await expect(pin(page, 'Dee Madeup')).toBeVisible();
  await pin(page, '3 people here, list them').click();
  await card(page).getByRole('button', { name: 'Bo Sample' }).click();
  await expect(card(page)).toContainText('Lisbon, Portugal · town center');
  await expect(card(page)).toContainText('Overdue by 12 days');
});

test('opens a person by mouse and by keyboard', async ({ page }) => {
  await openMap(page);
  await pin(page, 'Eli Fictive').hover();
  await expect(card(page)).toContainText('2 Example Road, Madrid');
  await card(page).getByRole('button', { name: 'Open person' }).click();
  await expect(map(page)).toBeHidden();
  expect(await exploreHistoryState(page)).toMatchObject({ workspace: 'relationships', directoryPersonID: 5 });

  await page.goBack();
  await pin(page, 'Eli Fictive').focus();
  await page.keyboard.press('Enter');
  await expect(card(page).getByRole('button', { name: 'Open person' })).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(card(page)).toHaveCount(0);
  await expect(pin(page, 'Eli Fictive')).toBeFocused();
});

test('keeps a chosen card on its person while the pointer crosses another pin', async ({ page }) => {
  await openMap(page);
  await pin(page, 'Eli Fictive').click();
  await expect(card(page).getByRole('button', { name: 'Open person' })).toBeFocused();
  await pin(page, '4 people, zoom in').hover();
  await expect(card(page).getByRole('button', { name: 'Open person' })).toBeFocused();
  await expect(card(page)).toContainText('Eli Fictive');
});

test('closes a card opened by pointing with Esc, wherever focus is', async ({ page }) => {
  await openMap(page);
  await page.getByRole('button', { name: 'Fit all' }).focus();
  await pin(page, 'Eli Fictive').hover();
  await expect(card(page)).toContainText('Eli Fictive');
  await page.keyboard.press('Escape');
  await expect(card(page)).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Fit all' })).toBeFocused();
});

test('keeps a pin on its place while zooming in', async ({ page }) => {
  // One person, so the groups stay the same all the way in.
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people: [people[4]] } }));
  await page.addInitScript(() => localStorage.setItem('msgvault.map.view', '[-3.7038,40.4168,2]'));
  await openMap(page);
  // Let the map read its groups this far out before zooming in.
  await expect(pin(page, 'Eli Fictive')).toBeVisible();
  const canvas = page.getByRole('region', { name: 'World map' });
  await canvas.focus();
  for (let zoom = 4; zoom <= 16; zoom += 2) {
    await page.keyboard.press('Shift+Equal');
    await expect.poll(() => savedZoom(page)).toBeCloseTo(zoom, 5);
  }
  const middle = async (box: ReturnType<typeof canvas.boundingBox>) => {
    const { x, y, width, height } = (await box)!;
    return [x + width / 2, y + height / 2];
  };
  const [x, y] = await middle(canvas.boundingBox());
  await expect(pin(page, 'Eli Fictive')).toBeVisible();
  await expect.poll(async () => {
    const [pinX, pinY] = await middle(pin(page, 'Eli Fictive').boundingBox());
    return Math.hypot(pinX! - x!, pinY! - y!);
  }).toBeLessThan(2);
});

test('fits people far apart north to south on a phone held sideways', async ({ page }) => {
  await page.setViewportSize({ width: 844, height: 390 });
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people: [
    { ...people[3], longitude: -21.9, latitude: 64.1 }, { ...people[4], longitude: 151.2, latitude: -33.9 },
  ] } }));
  await openMap(page);
  await page.getByRole('button', { name: 'Fit all' }).first().click();
  await expect(status(page)).toHaveText('2 in view, of 2 on the map');
});

test('keeps the zoom when a phone turns sideways and back', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await openMap(page);
  const before = await savedZoom(page);
  for (const [width, height] of [[844, 390], [390, 844]]) {
    await page.setViewportSize({ width: width!, height: height! });
    await expect.poll(() => page.locator('.maplibregl-canvas').evaluate((canvas) => canvas.clientWidth)).toBe(width);
  }
  await expect.poll(() => savedZoom(page)).toBeCloseTo(before, 5);
});

test('filters by organization and limits the map to a link\'s people', async ({ page }) => {
  await openMap(page, '&mapPeople=1,5');
  await expect(status(page)).toHaveText('2 in view, of 2 on the map');
  await page.getByRole('button', { name: 'Stop showing only 2 chosen people' }).click();
  await expect(status(page)).toHaveText('5 in view, of 5 on the map');

  const filter = page.getByRole('searchbox', { name: 'Filter people' });
  await filter.fill('harbour');
  await filter.press('Enter');
  await expect(status(page)).toHaveText('1 in view, of 1 on the map');
  await expect(pin(page, 'Ana Example')).toBeVisible();
});

test('shows a person from the list and reopens on the last view', async ({ page }) => {
  await openMap(page);
  const before = await savedZoom(page);
  const toggle = page.getByRole('button', { name: 'People in view' });
  await toggle.click();
  // Opening the list narrows the map without losing anyone from it.
  await expect.poll(() => savedZoom(page)).toBeLessThan(before);
  await expect(status(page)).toHaveText('5 in view, of 5 on the map');
  await toggle.click();
  await expect.poll(() => savedZoom(page)).toBeCloseTo(before, 5);
  await expect(status(page)).toHaveText('5 in view, of 5 on the map');
  await toggle.click();
  await page.getByRole('complementary', { name: 'People in view' }).getByText('Eli Fictive').click();
  await expect(card(page)).toContainText('Eli Fictive');
  await expect(status(page)).toHaveText('1 in view, of 5 on the map');

  await page.reload();
  await expect(status(page)).toHaveText('1 in view, of 5 on the map');
  await page.getByRole('button', { name: 'Fit all' }).click();
  await expect(status(page)).toHaveText('5 in view, of 5 on the map');
});

test('keeps the list card inside a phone held sideways', async ({ page }) => {
  await page.setViewportSize({ width: 844, height: 390 });
  const crowd = Array.from({ length: 60 }, (_, index) => ({ ...people[2], id: index + 1, display_name: `Crowd ${index}` }));
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people: crowd } }));
  await openMap(page);
  await pin(page, '60 people here, list them').click();
  await expect(card(page)).toContainText('and 10 more');
  await expectCardInside(page);
});

test('stays zoomed all the way out through the list', async ({ page }) => {
  // Farther out than the map goes, so it opens at its farthest zoom.
  await page.addInitScript(() => localStorage.setItem('msgvault.map.view', '[0,0,-2]'));
  await openMap(page);
  const before = await savedZoom(page);
  const width = () => page.locator('.maplibregl-canvas').evaluate((canvas) => canvas.clientWidth);
  const wide = await width();
  const toggle = page.getByRole('button', { name: 'People in view' });
  await toggle.click();
  await expect.poll(width).toBeLessThan(wide);
  await toggle.click();
  await expect.poll(width).toBe(wide);
  expect(await savedZoom(page)).toBeCloseTo(before, 5);
});

test('stacks the list under the map on a phone and keeps the card inside', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await openMap(page);
  const before = await savedZoom(page);
  const toggle = page.getByRole('button', { name: 'People in view' });
  await toggle.click();
  await expect.poll(() => savedZoom(page)).toBeLessThan(before);
  await expect(status(page)).toHaveText('5 in view, of 5 on the map');
  // Closing the list gives the space back, and the map returns to where it was.
  await toggle.click();
  await expect.poll(() => savedZoom(page)).toBeCloseTo(before, 5);
  await expect(status(page)).toHaveText('5 in view, of 5 on the map');
  await toggle.click();
  const list = page.getByRole('complementary', { name: 'People in view' });
  await list.getByText('Bo Sample').click();
  await expect(card(page)).toContainText('Overdue by 12 days');

  const bounds = (await page.getByRole('region', { name: 'World map' }).boundingBox())!;
  expect((await list.boundingBox())!.y).toBeGreaterThanOrEqual(bounds.y + bounds.height - 1);
  await expectCardInside(page);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

for (const theme of ['light', 'dark'] as const) {
  test(`${theme} map, list and card have no axe violations`, async ({ page }) => {
    await openMap(page);
    await setKitTheme(page, theme);
    await page.getByRole('button', { name: 'People in view' }).click();
    await page.getByRole('complementary', { name: 'People in view' }).getByText('Eli Fictive').click();
    await expect(card(page)).toContainText('Eli Fictive');
    expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
  });
}

test('lists everyone when the browser cannot draw the map', async ({ page }) => {
  await page.addInitScript(() => {
    const getContext = HTMLCanvasElement.prototype.getContext as (this: HTMLCanvasElement, ...args: unknown[]) => unknown;
    HTMLCanvasElement.prototype.getContext = function (this: HTMLCanvasElement, ...args: unknown[]) {
      return String(args[0]).startsWith('webgl') ? null : getContext.apply(this, args);
    } as typeof HTMLCanvasElement.prototype.getContext;
  });
  await openMap(page);
  await expect(status(page)).toHaveText("This browser can't draw the map, which needs WebGL");
  await page.getByRole('complementary', { name: 'People' }).getByText('Ana Example').click();
  await expect(map(page)).toBeHidden();
  expect(await exploreHistoryState(page)).toMatchObject({ workspace: 'relationships', directoryPersonID: 1 });
});
