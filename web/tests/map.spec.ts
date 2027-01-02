import AxeBuilder from '@axe-core/playwright';
import { expect, test, type Locator, type Page } from '@playwright/test';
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

const savedView = (page: Page) => page.evaluate(() => localStorage.getItem('msgvault.map.view'));
const savedZoom = async (page: Page) => (JSON.parse((await savedView(page))!) as number[])[2]!;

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
    await selectAllInView(page);
    await page.getByRole('button', { name: 'Selected people' }).click();
    await page.getByRole('button', { name: 'Fit all' }).first().click();
    await page.getByRole('complementary', { name: '5 selected' }).getByText('Eli Fictive').click();
    await expect(card(page)).toContainText('Eli Fictive');
    await page.keyboard.press('l');
    expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
  });
}

const selection = (page: Page) => map(page).getByRole('status', { name: 'Selection status' });
const cursor = (page: Page) => page.locator('.maplibregl-canvas-container');

/** Presses at the first point, passes through the rest and lets go, once `meanwhile` is done. */
async function drag(page: Page, points: [number, number][], meanwhile?: () => Promise<unknown>): Promise<void> {
  await page.mouse.move(...points[0]!);
  await page.mouse.down();
  for (const point of points.slice(1)) await page.mouse.move(...point, { steps: 4 });
  await meanwhile?.();
  await page.mouse.up();
}

async function boxDrag(page: Page, from: [number, number], to: [number, number]): Promise<void> {
  await page.keyboard.down('Shift');
  await drag(page, [from, to]);
  await page.keyboard.up('Shift');
}

/** The corners of a loop round something on the map, ending where it starts. */
async function loop(target: Locator, margin = 8): Promise<[number, number][]> {
  const { x, y, width, height } = (await target.boundingBox())!;
  const [left, top, right, bottom] = [x - margin, y - margin, x + width + margin, y + height + margin];
  return [[left, top], [right, top], [right, bottom], [left, bottom], [left, top]];
}

async function selectAllInView(page: Page): Promise<void> {
  await page.getByRole('button', { name: 'Select', exact: true }).click();
  await page.getByRole('menuitem', { name: 'All in view' }).click();
}

test('adds the people a lasso and a box are drawn round, without moving the map', async ({ page }) => {
  await openMap(page);
  // Parts Sintra from the people who share a place in Lisbon.
  await pin(page, '4 people, zoom in').click();
  await expect(pin(page, 'Dee Madeup')).toBeVisible();
  await expect(pin(page, '3 people here, list them')).toBeVisible();

  await page.keyboard.press('l');
  await expect(cursor(page)).toHaveCSS('cursor', 'crosshair');
  // The shape is in screen pixels, so a key that moves the map under it drops it: I resizes the map and an arrow pans
  // it.
  const dropsLoop = async (key: string) => {
    await drag(page, await loop(pin(page, '3 people here, list them')), async () => {
      await expect(page.locator('svg.lasso')).toHaveCount(1);
      await page.keyboard.press(key);
      await expect(page.locator('svg.lasso')).toHaveCount(0);
    });
    await expect(selection(page)).toHaveText('0 selected');
  };
  const width = () => page.locator('.maplibregl-canvas').evaluate((canvas) => canvas.clientWidth);
  const full = await width();
  await dropsLoop('i');
  await page.keyboard.press('i');
  await expect.poll(width).toBe(full);
  await dropsLoop('ArrowRight');

  const view = await savedView(page);
  await drag(page, await loop(pin(page, '3 people here, list them')));
  await expect(selection(page)).toHaveText('3 selected');
  await expect(pin(page, '3 people here, 3 selected, list them')).toBeVisible();
  await expect(pin(page, 'Dee Madeup')).toBeVisible();
  expect(await savedView(page)).toBe(view);

  await page.getByRole('button', { name: 'Selected people' }).click();
  const list = page.getByRole('complementary', { name: '3 selected' });
  await expect(list.getByRole('heading', { name: '3 selected' })).toBeVisible();

  await page.getByRole('button', { name: 'Fit all' }).first().click();
  const [from, , to] = await loop(pin(page, 'Eli Fictive'));
  await boxDrag(page, from!, to!);
  await expect(page.getByRole('complementary', { name: '4 selected' })).toContainText('Eli Fictive');
  await expect(pin(page, 'Eli Fictive, selected')).toBeVisible();

  await page.getByRole('button', { name: 'Clear selection' }).click();
  await expect(selection(page)).toHaveText('0 selected');

  // Leaving the window drops the shape, so letting go selects no one.
  await drag(page, await loop(pin(page, 'Eli Fictive')), async () => {
    await page.evaluate(() => { window.dispatchEvent(new Event('blur')); });
    await expect(page.locator('svg.lasso')).toHaveCount(0);
  });
  await expect(selection(page)).toHaveText('0 selected');

  // A slow drag keeps points 4px apart, so the shape's path stays short.
  const area = (await page.getByRole('region', { name: 'World map' }).boundingBox())!;
  const [x, y] = [area.x + 40, area.y + 40];
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x + 40, y, { steps: 40 });
  await page.mouse.move(x + 40, y + 40, { steps: 40 });
  const path = (await page.locator('svg.lasso path').getAttribute('d'))!;
  await page.mouse.up();
  const points = path.match(/[\d.]+ [\d.]+/g)!.map((point) => point.split(' ').map(Number));
  const gaps = points.slice(1).map(([px, py], index) => Math.hypot(px! - points[index]![0]!, py! - points[index]![1]!));
  expect(gaps.length).toBeGreaterThan(15);
  expect(Math.min(...gaps)).toBeGreaterThanOrEqual(4);

  // A press stops a map still flying to fit everyone, so the loop drawn then survives.
  const fitted = await savedZoom(page);
  await pin(page, '4 people, zoom in').click();
  await expect(pin(page, 'Dee Madeup')).toBeVisible();
  await expect.poll(() => savedZoom(page)).toBeGreaterThan(fitted);
  await page.emulateMedia({ reducedMotion: 'no-preference' });
  await page.getByRole('button', { name: 'Fit all' }).first().click();
  const most = (await page.getByRole('region', { name: 'World map' }).boundingBox())!;
  const [left, top] = [most.x + 40, most.y + 40];
  const [right, bottom] = [most.x + most.width - 40, most.y + most.height - 40];
  await drag(page, [[left, top], [right, top], [right, bottom], [left, bottom], [left, top]]);
  await expect(selection(page)).toHaveText(/^[1-5] selected$/);
  // It was still flying: stopped short of the view that fits everyone.
  expect(await savedZoom(page)).toBeGreaterThan(fitted);
});

test('marks part of a group, keeps a loop that overlaps itself and zooms to the selection', async ({ page }) => {
  await openMap(page);
  await pin(page, '4 people, zoom in').click();
  await expect(pin(page, 'Dee Madeup')).toBeVisible();
  await page.keyboard.press('l');
  // Twice round, so an even-odd fill would leave Dee out.
  const once = await loop(pin(page, 'Dee Madeup'));
  await drag(page, [...once, ...once]);
  await expect(selection(page)).toHaveText('1 selected');

  await page.getByRole('button', { name: 'Fit all' }).first().click();
  await expect(pin(page, '4 people, 1 selected, zoom in')).toContainText('1/4');

  const before = await savedZoom(page);
  await page.getByRole('button', { name: 'Zoom to selection' }).click();
  await expect.poll(() => savedZoom(page)).toBeCloseTo(12, 5);
  expect(before).toBeLessThan(12);
  // A map closer than that comes back out to it.
  await page.getByRole('region', { name: 'World map' }).focus();
  await page.keyboard.press('Shift+Equal');
  await expect.poll(() => savedZoom(page)).toBeCloseTo(14, 5);
  await page.getByRole('button', { name: 'Zoom to selection' }).click();
  await expect.poll(() => savedZoom(page)).toBeCloseTo(12, 5);

  // Far apart north to south, so the zoom puts the northern pin as high as it lets anyone go, under the bar.
  const tall = [
    { ...people[0], display_name: 'Middle Example', longitude: 0, latitude: 40 },
    { ...people[3], display_name: 'North Example', longitude: 0, latitude: 50 },
    { ...people[4], display_name: 'South Example', longitude: 0, latitude: 30 },
  ];
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people: tall } }));
  const zoomTo = page.getByRole('button', { name: 'Zoom to selection' });
  const belowBar = () => expect.poll(async () => {
    const over = (await page.locator('.map-page__selection').boundingBox())!;
    return (await pin(page, 'North Example, selected').boundingBox())!.y - (over.y + over.height);
  }).toBeGreaterThanOrEqual(0);
  // Goes to an address inside the open app, as a link does.
  const follow = (search: string) => page.evaluate((search) => {
    window.history.pushState(null, '', search);
    window.dispatchEvent(new PopStateEvent('popstate'));
  }, search);
  await page.setViewportSize({ width: 390, height: 844 });
  // A link's people are framed, whatever view was saved.
  await openMap(page, '&mapPeople=1,4,5');
  await selectAllInView(page);
  await zoomTo.click();
  await belowBar();

  // Framed afresh with no one selected, so the bar comes up over the northern pin. A link followed on the open page
  // then frames its people below the bar, wrapped by the hidden count.
  await openMap(page, '&mapPeople=1,4,5');
  await selectAllInView(page);
  await follow('/?workspace=map&mapPeople=4,5');
  await expect(selection(page)).toHaveText('3 selected (1 hidden by filter)');
  await belowBar();

  // Coming back to the link frames them on a new map, which finds the bar already there.
  await follow('/?workspace=sources');
  await expect(map(page)).toBeHidden();
  await page.goBack();
  await expect(selection(page)).toHaveText('3 selected (1 hidden by filter)');
  await belowBar();

  // A map too short to leave the bar's room still frames them.
  const mapHeight = () => page.locator('.maplibregl-canvas').evaluate((canvas) => canvas.clientHeight);
  await page.setViewportSize({ width: 390, height: 844 - await mapHeight() + 130 });
  await expect.poll(mapHeight).toBe(130);
  await page.getByRole('region', { name: 'World map' }).focus();
  await page.keyboard.press('Shift+Equal');
  await page.keyboard.press('Shift+Equal');
  await expect(status(page)).toHaveText('No one in view');
  await zoomTo.click();
  await expect(status(page)).toHaveText('2 in view, of 2 on the map');
});

test('selects across the 180th meridian and on a repeat of the world', async ({ page }) => {
  const apart = [
    { ...people[3], display_name: 'East Example', longitude: 150, latitude: 0 },
    { ...people[4], display_name: 'West Example', longitude: -150, latitude: 0 },
  ];
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people: apart } }));
  await openMap(page);
  const openAt = async (view: string) => {
    await page.evaluate((view) => localStorage.setItem('msgvault.map.view', view), view);
    await openMap(page);
    await expect(pin(page, 'East Example')).toBeVisible();
  };

  await openAt('[180,0,2]');
  const east = (await pin(page, 'East Example').boundingBox())!;
  const west = (await pin(page, 'West Example').boundingBox())!;
  await boxDrag(page, [east.x - 8, east.y - 8], [west.x + west.width + 8, west.y + west.height + 8]);
  await expect(selection(page)).toHaveText('2 selected');
  await page.getByRole('button', { name: 'Clear selection' }).click();

  // Zoomed right out, the world is as wide as the map is tall, and West shows again east of East, without a pin.
  await openAt('[0,0,0]');
  const bounds = (await page.getByRole('region', { name: 'World map' }).boundingBox())!;
  const x = bounds.x + bounds.width / 2 + bounds.height * 210 / 360;
  const y = bounds.y + bounds.height / 2;
  // A drag too small to hold an area selects no one.
  await boxDrag(page, [x, y], [x + 1, y + 1]);
  await expect(selection(page)).toHaveText('0 selected');
  await boxDrag(page, [x - 20, y - 20], [x + 20, y + 20]);
  await expect(selection(page)).toHaveText('1 selected');
  await page.getByRole('button', { name: 'Selected people' }).click();
  await expect(page.getByRole('complementary', { name: '1 selected' })).toContainText('West Example');
});

test('draws no shape from a pin, and takes Esc one step at a time', async ({ page }) => {
  await openMap(page);
  const view = await savedView(page);
  const [from, , to] = await loop(pin(page, 'Eli Fictive'), 40);
  const eli = (await pin(page, 'Eli Fictive').boundingBox())!;
  // Inside the pin but off the person's point, so a box drawn from here would hold them.
  await boxDrag(page, [eli.x + 6, eli.y + 6], to!);
  await expect(selection(page)).toHaveText('0 selected');
  expect(await savedView(page)).toBe(view);

  // A box is in screen pixels too, so a key that moves the map drops it.
  await page.keyboard.down('Shift');
  await page.mouse.move(...from!);
  await page.mouse.down();
  await page.mouse.move(...to!, { steps: 4 });
  await expect(page.locator('.maplibregl-boxzoom')).toBeVisible();
  // With Shift still held the app has no shortcut for the key, so let go of it first.
  await page.keyboard.up('Shift');
  await page.keyboard.press('f');
  await expect(page.locator('.maplibregl-boxzoom')).toHaveCount(0);
  await page.mouse.up();
  await expect(selection(page)).toHaveText('0 selected');

  await selectAllInView(page);
  await expect(selection(page)).toHaveText('5 selected');
  // Esc drops the box being drawn, and nothing else.
  await page.keyboard.down('Shift');
  await page.mouse.move(...from!);
  await page.mouse.down();
  await page.mouse.move(...to!, { steps: 4 });
  await expect(page.locator('.maplibregl-boxzoom')).toBeVisible();
  // With Shift still held the app has no shortcut for the key, so let go of it first.
  await page.keyboard.up('Shift');
  await page.keyboard.press('Escape');
  await page.mouse.up();
  await expect(selection(page)).toHaveText('5 selected');

  await page.keyboard.press('l');
  await pin(page, 'Eli Fictive, selected').click();
  await expect(card(page).getByRole('button', { name: 'Open person' })).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(card(page)).toHaveCount(0);
  await expect(cursor(page)).toHaveCSS('cursor', 'crosshair');
  await expect(selection(page)).toHaveText('5 selected');
  await page.keyboard.press('Escape');
  await expect(cursor(page)).toHaveCSS('cursor', 'grab');
  await expect(selection(page)).toHaveText('5 selected');
  await page.keyboard.press('Escape');
  await expect(selection(page)).toHaveText('0 selected');
});

test('keeps a filtered-out person in the selection, and fits a phone', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await openMap(page);
  const area = () => page.locator('.maplibregl-map').boundingBox();
  const before = await area();
  await selectAllInView(page);
  await expect(selection(page)).toHaveText('5 selected');
  const filter = page.getByRole('searchbox', { name: 'Filter people' });
  // A hover card goes with its pin, though its person stays selected.
  await pin(page, 'Eli Fictive, selected').hover();
  await expect(card(page)).toContainText('Eli Fictive');
  await page.keyboard.press('/');
  await expect(filter).toBeFocused();
  await page.keyboard.type('harbour');
  await page.keyboard.press('Enter');
  await expect(selection(page)).toHaveText('5 selected (4 hidden by filter)');
  await expect(card(page)).toHaveCount(0);
  // The bar lies over the map, which keeps its size, so the pins keep their places.
  expect(await area()).toEqual(before);

  // Their row still opens their card, which stays.
  await page.getByRole('button', { name: 'Selected people' }).click();
  await page.getByRole('complementary', { name: '5 selected' }).getByText('Eli Fictive').click();
  await expect(card(page).getByRole('button', { name: 'Open person' })).toBeFocused();
  await expect(card(page)).toContainText('2 Example Road, Madrid');
  await expect(status(page)).toHaveText('No one in view');
  await expect(card(page)).toContainText('Eli Fictive');
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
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

/** Stubs the four group routes and returns what the page writes to them. */
async function stubGroups(page: Page): Promise<[string, unknown][]> {
  const writes: [string, unknown][] = [];
  const group = (id: number, name: string) => ({
    id, name, icon: '', position: id, member_count: 0, created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  });
  const groups = [group(7, 'Investors'), group(8, 'Lisbon')];
  await page.route('**/api/v1/person-groups', (route) => {
    if (route.request().method() === 'GET') return route.fulfill({ json: { groups } });
    const { name } = route.request().postDataJSON() as { name: string };
    writes.push(['create', name]);
    return route.fulfill({ status: 201, json: group(9, name) });
  });
  // Who is in which group, so that the answers name only those a write changed.
  const members = new Set<string>();
  const member = (url: string, person: number) => `${new URL(url).pathname.split('/')[4]}:${person}`;
  await page.route('**/api/v1/person-groups/*/members', (route) => {
    const { person_ids } = route.request().postDataJSON() as { person_ids: number[] };
    writes.push(['add', person_ids]);
    const added = person_ids.filter((id) => !members.has(member(route.request().url(), id)));
    for (const id of added) members.add(member(route.request().url(), id));
    return route.fulfill({ json: { added_person_ids: added } });
  });
  await page.route('**/api/v1/person-groups/*/members/remove', (route) => {
    const { person_ids } = route.request().postDataJSON() as { person_ids: number[] };
    writes.push(['remove', person_ids]);
    const removed = person_ids.filter((id) => members.delete(member(route.request().url(), id)));
    return route.fulfill({ json: { removed_person_ids: removed } });
  });
  return writes;
}

const addButton = (page: Page) => page.getByRole('button', { name: 'Add to group', exact: true });
const groupDialog = (page: Page) => page.getByRole('dialog', { name: 'Add to group' });
const groupField = (page: Page) => groupDialog(page).getByRole('button', { name: 'Find or create a group' });
const result = (page: Page, text: string) => groupDialog(page).getByRole('status').filter({ hasText: text });
const undoButton = (page: Page) => groupDialog(page).getByRole('button', { name: 'Undo' });

test('adds a lasso selection to a new group and undoes it by keyboard', async ({ page }) => {
  const writes = await stubGroups(page);
  await openMap(page);
  await pin(page, '4 people, zoom in').click();
  await expect(pin(page, 'Dee Madeup')).toBeVisible();
  await page.keyboard.press('l');
  await drag(page, await loop(pin(page, '3 people here, list them')));
  await expect(selection(page)).toHaveText('3 selected');

  // Esc closes the list, then the dialog, and leaves the selection and the lasso.
  await addButton(page).focus();
  await page.keyboard.press('Enter');
  await expect(groupField(page)).toBeFocused();
  await page.keyboard.press('Enter');
  const search = groupDialog(page).getByRole('combobox');
  await expect(search).toBeFocused();
  await expect(groupDialog(page).getByRole('option', { name: 'Lisbon' })).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(search).toHaveCount(0);
  await expect(groupField(page)).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(groupDialog(page)).toHaveCount(0);
  await expect(addButton(page)).toBeFocused();
  await expect(selection(page)).toHaveText('3 selected');
  await expect(cursor(page)).toHaveCSS('cursor', 'crosshair');

  // The map's keys do nothing behind the dialog.
  await page.keyboard.press('Enter');
  await groupDialog(page).getByRole('button', { name: 'Close' }).focus();
  const view = await savedView(page);
  for (const key of ['f', 'i', 'l']) await page.keyboard.press(key);
  await expect(page.getByRole('complementary', { name: '3 selected' })).toHaveCount(0);
  await expect(cursor(page)).toHaveCSS('cursor', 'crosshair');
  expect(await savedView(page)).toBe(view);

  // Typing on the closed field starts the search.
  await groupField(page).focus();
  await page.keyboard.type('Walkers');
  await expect(search).toHaveValue('Walkers');
  await expect(groupDialog(page).getByRole('option', { name: 'Create group "Walkers"' })).toBeVisible();
  await page.keyboard.press('Enter');
  await expect(result(page, 'Added 3 people to Walkers')).toBeVisible();
  await expect(groupField(page)).toBeFocused();
  await expect(selection(page)).toHaveText('3 selected');

  await page.keyboard.press('Tab');
  await expect(undoButton(page)).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(result(page, 'Removed 3 people from Walkers')).toBeVisible();
  // Undo is gone, so the title takes its focus.
  await expect(groupDialog(page).getByRole('heading', { name: 'Add to group' })).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(groupDialog(page)).toHaveCount(0);
  await expect(addButton(page)).toBeFocused();
  expect(writes).toEqual([['create', 'Walkers'], ['add', [1, 2, 3]], ['remove', [1, 2, 3]]]);
});

for (const [width, height] of [[1280, 720], [844, 390]] as const) {
  test(`adds one person from a card and returns to their pin at ${width}×${height}`, async ({ page }) => {
    await page.setViewportSize({ width, height });
    const writes = await stubGroups(page);
    await openMap(page);
    await pin(page, 'Eli Fictive').focus();
    await page.keyboard.press('Enter');
    await expect(card(page).getByRole('button', { name: 'Open person' })).toBeFocused();
    await expectCardInside(page);
    const add = card(page).getByRole('button', { name: 'Add to group' });
    await page.keyboard.press('Tab');
    await expect(add).toBeFocused();
    await page.keyboard.press('Enter');
    await expect(groupDialog(page)).toContainText('Eli Fictive');
    await expect(card(page)).toHaveCount(0);

    await page.keyboard.press('Escape');
    await expect(groupDialog(page)).toHaveCount(0);
    await expect(pin(page, 'Eli Fictive')).toBeFocused();
    await expect(card(page)).toContainText('Eli Fictive');

    await add.click();
    await groupField(page).click();
    await groupDialog(page).getByRole('option', { name: 'Lisbon' }).click();
    await expect(result(page, 'Added 1 person to Lisbon')).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(groupDialog(page)).toHaveCount(0);
    await expect(pin(page, 'Eli Fictive')).toBeFocused();
    expect(writes).toEqual([['add', [5]]]);
  });
}

test.describe('on a touch phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });

  test('keeps the selection bar inside the map, which keeps its size', async ({ page }) => {
    await stubGroups(page);
    await openMap(page);
    const area = () => page.locator('.maplibregl-map').boundingBox();
    const before = (await area())!;
    await selectAllInView(page);
    const filter = page.getByRole('searchbox', { name: 'Filter people' });
    await filter.fill('harbour');
    await filter.press('Enter');
    await expect(selection(page)).toHaveText('5 selected (4 hidden by filter)');

    expect(await area()).toEqual(before);
    for (const name of ['Zoom to selection', 'Add to group', 'Clear selection']) {
      const button = (await page.getByRole('button', { name }).boundingBox())!;
      expect(button.x).toBeGreaterThanOrEqual(before.x);
      expect(button.x + button.width).toBeLessThanOrEqual(before.x + before.width);
      expect(button.y + button.height).toBeLessThanOrEqual(before.y + before.height);
    }
    await addButton(page).tap();
    await expect(groupDialog(page)).toContainText('5 selected (4 hidden by filter)');
    await expect(groupField(page)).toBeFocused();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);

    // Results pile up in the dialog, where they cover neither its controls nor, once it is closed, the bar's.
    for (const [name, line] of [
      ['Investors', 'Added 5 people to Investors'],
      ['Lisbon', 'Added 5 people to Lisbon'],
      ['Investors', '5 people are already in Investors'],
    ] as const) {
      await groupField(page).tap();
      await groupDialog(page).getByRole('option', { name }).tap();
      await expect(result(page, line)).toBeVisible();
    }
    // The last one added nobody, so it has no Undo.
    await expect(undoButton(page)).toHaveCount(2);
    await groupField(page).tap({ trial: true });
    await groupDialog(page).getByRole('button', { name: 'Close' }).tap();
    await expect(groupDialog(page)).toHaveCount(0);
    for (const name of ['Zoom to selection', 'Add to group', 'Clear selection']) {
      await page.getByRole('button', { name }).tap({ trial: true });
    }
  });
});

for (const theme of ['light', 'dark'] as const) {
  test(`${theme} Add to group dialog has no axe violations`, async ({ page }) => {
    await stubGroups(page);
    await openMap(page);
    await setKitTheme(page, theme);
    await selectAllInView(page);
    await addButton(page).click();
    await groupField(page).click();
    await expect(groupDialog(page).getByRole('option', { name: 'Lisbon' })).toBeVisible();
    expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
    await groupDialog(page).getByRole('option', { name: 'Lisbon' }).click();
    await expect(result(page, 'Added 5 people to Lisbon')).toBeVisible();
    expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
  });
}
