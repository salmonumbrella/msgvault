import AxeBuilder from '@axe-core/playwright';
import { expect, test, type Page } from '@playwright/test';
import { exploreHistoryState } from './explore-state';
import { expectKitTheme, setKitTheme, stubOperationStatus } from './kit-ui';
import { townArchive } from './pmtiles-fixture';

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
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people, basemap: 'outline' } }));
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
  const asked: string[] = [];
  page.on('request', (request) => { if (mapFiles.test(request.url())) asked.push(request.url()); });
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
  await expect(map(page)).toContainText('Map data: Natural Earth, GeoNames');
  expect(asked).toEqual([]);
  await expect(page.locator('html')).toHaveAttribute('data-submitted', '1');

  await pin(page, '4 people, zoom in').click();
  await expect(pin(page, 'Dee Madeup')).toBeVisible();
  await pin(page, '3 people here, list them').click();
  await card(page).getByRole('button', { name: 'Bo Sample' }).click();
  await expect(card(page)).toContainText('Lisbon, Portugal · town center');
  await expect(card(page)).toContainText('Overdue by 12 days');
});

test('opens, holds and closes a person card', async ({ page }) => {
  await openMap(page);
  // By mouse.
  await pin(page, 'Eli Fictive').hover();
  await expect(card(page)).toContainText('2 Example Road, Madrid');
  await card(page).getByRole('button', { name: 'Open person' }).click();
  await expect(map(page)).toBeHidden();
  expect(await exploreHistoryState(page)).toMatchObject({ workspace: 'relationships', directoryPersonID: 5 });

  // By keyboard, closing with Esc from inside the card.
  await page.goBack();
  await pin(page, 'Eli Fictive').focus();
  await page.keyboard.press('Enter');
  await expect(card(page).getByRole('button', { name: 'Open person' })).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(card(page)).toHaveCount(0);
  await expect(pin(page, 'Eli Fictive')).toBeFocused();

  // A chosen card stays on its person while the pointer crosses another pin.
  await pin(page, 'Eli Fictive').click();
  await expect(card(page).getByRole('button', { name: 'Open person' })).toBeFocused();
  await pin(page, '4 people, zoom in').hover();
  await expect(card(page).getByRole('button', { name: 'Open person' })).toBeFocused();
  await expect(card(page)).toContainText('Eli Fictive');
  await page.keyboard.press('Escape');
  await expect(card(page)).toHaveCount(0);

  // A card opened by pointing closes with Esc while focus is elsewhere.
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

test('fits people far apart on a phone held either way', async ({ page }) => {
  await page.setViewportSize({ width: 844, height: 390 });
  let apart = [{ ...people[3], longitude: 15.6, latitude: 78.2 }, { ...people[4], longitude: -68.3, latitude: -54.8 }];
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people: apart } }));
  await openMap(page);
  await page.getByRole('button', { name: 'Fit all' }).first().click();
  await expect(status(page)).toHaveText('2 in view, of 2 on the map');

  // Upright, these are wider apart than the padded map and still fit across the whole of it.
  apart = [-87, 0, 87].map((longitude, index) => ({ ...people[index]!, longitude, latitude: 0 }));
  await page.setViewportSize({ width: 390, height: 844 });
  await openMap(page);
  await page.getByRole('button', { name: 'Fit all' }).first().click();
  await expect(status(page)).toHaveText('3 in view, of 3 on the map');
});

test('keeps focus when the status line\'s Fit all goes', async ({ page }) => {
  // Open sea, with no one in view.
  await page.addInitScript(() => localStorage.setItem('msgvault.map.view', '[-35,5,6]'));
  await page.goto('/?workspace=map');
  await expect(status(page)).toHaveText('No one in view');
  const header = page.getByRole('button', { name: 'Fit all' }).first();
  await page.getByRole('button', { name: 'Fit all' }).nth(1).press('Enter');
  await expect(status(page)).toHaveText('5 in view, of 5 on the map');
  await expect(header).toBeFocused();
});

test('keeps the zoom when a phone turns sideways and back', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await openMap(page);
  const before = await savedZoom(page);
  for (const [width, height] of [[844, 390], [390, 844]]) {
    await page.setViewportSize({ width: width!, height: height! });
    await expect.poll(() => page.locator('.maplibregl-canvas').evaluate((canvas) => canvas.clientWidth)).toBe(width);
    await expect.poll(() => savedZoom(page)).toBeCloseTo(before, 5);
  }
});

test('filters by organization and limits the map to a link\'s people', async ({ page }) => {
  await openMap(page, '&mapPeople=1,5');
  await expect(status(page)).toHaveText('2 in view, of 2 on the map');
  await page.getByRole('button', { name: 'Stop showing only 2 chosen people' }).click();
  await expect(status(page)).toHaveText('5 in view, of 5 on the map');
  await expect(page.getByRole('button', { name: 'Fit all' })).toBeFocused();

  const filter = page.getByRole('searchbox', { name: 'Filter people' });
  await filter.fill('harbour');
  await filter.press('Enter');
  await expect(status(page)).toHaveText('1 in view, of 1 on the map');
  await expect(pin(page, 'Ana Example')).toBeVisible();
});

test('keeps cards inside a phone held sideways', async ({ page }) => {
  await page.setViewportSize({ width: 844, height: 390 });
  const crowd = Array.from({ length: 60 }, (_, index) => ({ ...people[2], id: index + 1, display_name: `Crowd ${index}` }));
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people: crowd } }));
  await openMap(page);
  await pin(page, '60 people here, list them').click();
  await expect(card(page)).toContainText('and 10 more');
  await expectCardInside(page);

  // A long organization and address leave Open person on the map.
  const wordy = {
    ...people[4],
    organizations: ['Example Institute of Applied Mathematics and Computational Sciences', 'Sample University Department of Applied Mathematics'],
    address: `${'Example Business Park, '.repeat(20)}2 Example Road, Madrid`,
  };
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people: [wordy] } }));
  await openMap(page, '&mapPeople=5');
  await pin(page, 'Eli Fictive').click();
  await expect(card(page).getByRole('button', { name: 'Open person' })).toBeFocused();
  await expectCardInside(page);
});

test('keeps cards inside an upright phone near either edge', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  // At zoom 6 the world is 32768px wide, so each pin stands this many pixels across the map.
  const across = [30, 130, 260, 360].map((x, index) => ({
    ...people[4], id: index + 1, display_name: `Pin at ${x}px`, longitude: (x - 195) * 360 / 32768, latitude: 0,
    // Long enough to give the card its full width.
    organizations: ['Example Institute of Applied Mathematics and Sample Sciences'],
  }));
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people: across } }));
  await page.addInitScript(() => localStorage.setItem('msgvault.map.view', '[0,0,6]'));
  await openMap(page);

  for (const { display_name } of across) {
    await pin(page, display_name).focus();
    await expectCardInside(page);
    await page.keyboard.press('Escape');
    await expect(card(page)).toHaveCount(0);

    await pin(page, display_name).click();
    await expect(card(page).getByRole('button', { name: 'Open person' })).toBeFocused();
    await expectCardInside(page);
    await page.keyboard.press('Escape');
    await expect(card(page)).toHaveCount(0);
    // A pin left under the pointer would open its card again, over the next pin.
    await page.mouse.move(0, 0);
  }
});

test('draws a map less than 128px tall', async ({ page }) => {
  const tall = () => page.locator('.maplibregl-canvas').evaluate((canvas) => canvas.clientHeight);
  const fitAll = async () => {
    await page.getByRole('button', { name: 'Fit all' }).first().click();
    await expect(status(page)).toHaveText('5 in view, of 5 on the map');
  };
  // Opened that short.
  await page.setViewportSize({ width: 844, height: 250 });
  await openMap(page);
  expect(await tall()).toBeLessThan(128);
  await fitAll();

  // Shrunk that far while open.
  await page.setViewportSize({ width: 844, height: 390 });
  await expect.poll(tall).toBeGreaterThan(128);
  await page.setViewportSize({ width: 844, height: 250 });
  await expect.poll(tall).toBeLessThan(128);
  await fitAll();
});

for (const screen of ['desktop', 'phone'] as const) {
  test(`${screen}: keeps the zoom while the list opens and closes`, async ({ page }) => {
    if (screen === 'phone') await page.setViewportSize({ width: 390, height: 844 });
    await openMap(page);
    const before = await savedZoom(page);
    // The list takes height from the map on a phone, and width elsewhere.
    const side = screen === 'phone' ? 'clientHeight' : 'clientWidth';
    const size = () => page.locator('.maplibregl-canvas').evaluate((canvas, side) => canvas[side], side);
    const full = await size();
    const toggle = page.getByRole('button', { name: 'People in view' });
    const list = page.getByRole('complementary', { name: 'People in view' });

    // Opening the list makes the map smaller. The size comes first, as the zoom can only be wrong once it has resized.
    await toggle.click();
    await expect.poll(size).toBeLessThan(full);
    await expect.poll(() => savedZoom(page)).toBeCloseTo(before, 5);
    // Closing it gives the space back.
    await toggle.click();
    await expect.poll(size).toBe(full);
    await expect.poll(() => savedZoom(page)).toBeCloseTo(before, 5);
    await expect(status(page)).toHaveText('5 in view, of 5 on the map');

    // Opening a person with the list open, and coming Back, keeps the zoom too.
    await toggle.click();
    await expect.poll(size).toBeLessThan(full);
    // Anyone the smaller map left out is back in the list after Fit all.
    await page.getByRole('button', { name: 'Fit all' }).first().click();
    await expect(status(page)).toHaveText('5 in view, of 5 on the map');
    const listed = await savedZoom(page);
    await list.getByText('Eli Fictive').click();
    await card(page).getByRole('button', { name: 'Open person' }).click();
    await expect(map(page)).toBeHidden();
    await page.goBack();
    await expect(status(page)).toHaveText(/in view, of 5 on the map/);
    await expect.poll(size).toBe(full);
    await expect.poll(() => savedZoom(page)).toBeCloseTo(listed, 5);
    await toggle.click();
    await expect.poll(size).toBeLessThan(full);
    await expect.poll(() => savedZoom(page)).toBeCloseTo(listed, 5);

    if (screen === 'desktop') {
      // Choosing from the list moves the map, which reopens there.
      await list.getByText('Eli Fictive').click();
      await expect(card(page)).toContainText('Eli Fictive');
      await expect(status(page)).toHaveText('1 in view, of 5 on the map');
      await page.reload();
      await expect(status(page)).toHaveText('1 in view, of 5 on the map');
      await page.getByRole('button', { name: 'Fit all' }).click();
      await expect(status(page)).toHaveText('5 in view, of 5 on the map');
    }
    if (screen === 'phone') {
      // The list is stacked under the map, and nothing scrolls sideways.
      const bounds = (await page.getByRole('region', { name: 'World map' }).boundingBox())!;
      expect((await list.boundingBox())!.y).toBeGreaterThanOrEqual(bounds.y + bounds.height - 1);
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
    }
  });
}

for (const theme of ['light', 'dark'] as const) {
  test(`${theme} map, list and card have no axe violations`, async ({ page }) => {
    await openMap(page);
    await setKitTheme(page, theme);
    await page.getByRole('button', { name: 'People in view' }).click();
    await page.getByRole('button', { name: 'Fit all' }).first().click();
    await page.getByRole('complementary', { name: 'People in view' }).getByText('Eli Fictive').click();
    await expect(card(page)).toContainText('Eli Fictive');
    expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
  });
}

/** A 1×1 PNG, standing in for the sprite sheet. */
const pixel = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAAC0lEQVR42mNgAAIAAAUAAen63NgAAAAASUVORK5CYII=', 'base64');
const mapFiles = /\/api\/v1\/map\/(basemap|fonts|sprites)/;

/** Serves a local basemap as the daemon does, once `ready`, and lists the map files the page asks for. */
async function serveBasemap(page: Page, archive: Buffer, ready = Promise.resolve()): Promise<string[]> {
  const asked: string[] = [];
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people, basemap: 'local' } }));
  await page.route(mapFiles, async (route) => {
    const path = decodeURIComponent(new URL(route.request().url()).pathname).replace('/api/v1/map/', '');
    asked.push(path);
    if (path === 'basemap.pmtiles') {
      await ready;
      const [, from, to] = /bytes=(\d+)-(\d+)/.exec(route.request().headers()['range']!)!;
      const body = archive.subarray(Number(from), Number(to) + 1);
      const range = `bytes ${from}-${Number(from) + body.length - 1}/${archive.length}`;
      return route.fulfill({ status: 206, headers: { 'Content-Range': range }, body });
    }
    if (path.endsWith('.json')) return route.fulfill({ json: {} });
    // An empty body is a font with no letters.
    return route.fulfill({ body: path.endsWith('.png') ? pixel : '' });
  });
  return asked;
}

for (const [basemap, zoom] of [['outline', 7], ['local', 6.9]] as const) {
  test(`fits close towns at zoom ${zoom} on the ${basemap} map`, async ({ page }) => {
    const towns = [people[0], { ...people[3], longitude: -8.7393, latitude: 38.7223 }];
    await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people: towns, basemap } }));
    await openMap(page);
    await expect.poll(() => savedZoom(page)).toBeCloseTo(zoom, 5);
  });
}

test('draws the local basemap and keeps the pins, card and view through a theme switch', async ({ page }) => {
  const asked = await serveBasemap(page, townArchive());
  await openMap(page);
  await expect(map(page)).toContainText('Map data: © OpenStreetMap contributors, Natural Earth, GeoNames');
  // Only the town in the archive has a name to draw, so asking for its letters means the archive was read.
  await expect.poll(() => asked).toContain('fonts/Noto Sans Regular/0-255.pbf');
  expect(asked).toContain('sprites/light.json');

  await pin(page, '4 people, zoom in').click();
  await pin(page, 'Dee Madeup').click();
  await expect(card(page)).toContainText('Dee Madeup');
  const zoom = await savedZoom(page);

  // The system's scheme changes, which leaves focus on the card.
  await page.emulateMedia({ colorScheme: 'dark' });
  await expectKitTheme(page, 'dark');
  await expect.poll(() => asked).toContain('sprites/dark.json');
  await expect(card(page)).toContainText('Dee Madeup');
  await expect(pin(page, 'Dee Madeup')).toBeVisible();
  expect(await savedZoom(page)).toBeCloseTo(zoom, 5);
});

test('shows pins before the streets and keeps the outline when the map file cannot be read', async ({ page }) => {
  let answer!: () => void;
  await serveBasemap(page, Buffer.from('not a map'.repeat(20)), new Promise<void>((resolve) => { answer = resolve; }));
  const errors: string[] = [];
  page.on('console', (message) => { if (message.type() === 'error') errors.push(message.text()); });
  await openMap(page);
  await pin(page, '4 people, zoom in').click();
  await expect(pin(page, 'Dee Madeup')).toBeVisible();

  answer();
  await expect.poll(() => errors.join()).toContain('magic number');
  await expect(status(page)).toHaveText('4 in view, of 5 on the map');
  await expect(pin(page, 'Dee Madeup')).toBeVisible();
});

test('keeps the outline and says so when the local map is missing', async ({ page }) => {
  const asked: string[] = [];
  page.on('request', (request) => { if (mapFiles.test(request.url())) asked.push(request.url()); });
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people, basemap: 'missing' } }));
  await openMap(page);
  await expect(map(page).getByRole('status').filter({ hasText: "Your local map isn't available, so this is the outline." })).toBeVisible();
  await expect(map(page)).toContainText('Map data: Natural Earth, GeoNames');
  await pin(page, 'Eli Fictive').click();
  await expect(card(page)).toContainText('Eli Fictive');
  expect(asked).toEqual([]);
});

test('says when the browser cannot draw the map', async ({ page }) => {
  await page.addInitScript(() => {
    const getContext = HTMLCanvasElement.prototype.getContext as (this: HTMLCanvasElement, ...args: unknown[]) => unknown;
    HTMLCanvasElement.prototype.getContext = function (this: HTMLCanvasElement, ...args: unknown[]) {
      return String(args[0]).startsWith('webgl') ? null : getContext.apply(this, args);
    } as typeof HTMLCanvasElement.prototype.getContext;
  });
  await openMap(page);
  await expect(status(page)).toHaveText("This browser can't draw the map, which needs WebGL");
});
