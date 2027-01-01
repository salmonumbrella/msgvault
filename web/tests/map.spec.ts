import AxeBuilder from '@axe-core/playwright';
import { expect, test, type Page, type Route } from '@playwright/test';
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
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people, unplaced: [] } }));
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
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people: [people[4]], unplaced: [] } }));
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
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people: apart, unplaced: [] } }));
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
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people: crowd, unplaced: [] } }));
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
  await page.route('**/api/v1/map/people', (route) => route.fulfill({ json: { people: [wordy], unplaced: [] } }));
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
    await page.getByRole('button', { name: 'People in view' }).click();
    await page.getByRole('button', { name: 'Fit all' }).first().click();
    await page.getByRole('complementary', { name: 'People in view' }).getByText('Eli Fictive').click();
    await expect(card(page)).toContainText('Eli Fictive');
    expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
  });
}

const sam = { id: 6, display_name: 'Sam Example', address: '14 Example Row, Nowhere', reason: 'town_not_found' };
const unplaced = [sam, { id: 7, display_name: 'Noa Sample', address: 'PO Box 3', reason: 'no_town' }];
const eli = people[4]!;

/** One address for whoever is asked about. A save moves them on the map, and places Sam. */
async function editable(page: Page): Promise<void> {
  let saved: { latitude: number; longitude: number } | undefined;
  let id = 0;
  await page.route('**/api/v1/people/*/profile', async (route) => {
    const request = route.request();
    id = Number(new URL(request.url()).pathname.split('/').at(-2));
    const address = {
      person_id: id, address_kind: 'postal', original_value: '', street_address: '2 Example Road', locality: 'Madrid',
      country_name: 'Spain', geo_uri: id === eli.id ? 'geo:40.4168,-3.7038' : undefined,
      envelope: { id: 40, ordinal: 0, source: 'user', vcard: {} },
    };
    if (request.method() === 'PATCH') {
      const [latitude, longitude] = request.postDataJSON().addresses.add[0].geo_uri.slice(4).split(',').map(Number);
      saved = { latitude, longitude };
    }
    await route.fulfill({ json: { addresses: [address] }, headers: { ETag: '"1"' } });
  });
  await page.route('**/api/v1/map/people', (route) => {
    const moved = { ...saved, pin_source: 'saved_point' };
    const placed = !saved ? people : id === sam.id
      ? [...people, { ...eli, ...moved, id: sam.id, display_name: sam.display_name }]
      : people.map((person) => (person.id === id ? { ...person, ...moved } : person));
    return route.fulfill({ json: { people: placed, unplaced: saved && id === sam.id ? unplaced.slice(1) : unplaced } });
  });
  await page.route('**/api/v1/map/places?*', (route) => route.fulfill({
    json: { places: [{ label: 'Toledo, Castile-La Mancha, Spain', latitude: 39.8628, longitude: -4.0273 }] },
  }));
}

const dialog = (page: Page, name: string) => page.getByRole('dialog', { name });
const marker = (page: Page, name = eli.display_name) => page.getByRole('button', { name: `Pin for ${name}` });
const corner = async (page: Page) => {
  const { x, y } = (await marker(page).boundingBox())!;
  return { x, y };
};
/** How far the pin is from where it should be, in screen pixels. */
const offBy = (page: Page, at: { x: number; y: number }) => async () => {
  const now = await corner(page);
  return Math.hypot(now.x - at.x, now.y - at.y);
};

async function adjustEli(page: Page): Promise<void> {
  await pin(page, eli.display_name).click();
  await card(page).getByRole('button', { name: 'Adjust pin' }).click();
  await expect(marker(page)).toBeVisible();
}

async function dragDuringSearch(page: Page, box: { x: number; y: number; width: number }) {
  const adjusting = dialog(page, 'Adjust pin');
  await page.route('**/api/v1/map/places?*', async (route) => {
    await page.mouse.move(box.x + box.width / 2, box.y + 12);
    await page.mouse.down();
    await page.mouse.move(box.x + box.width / 2 + 60, box.y + 42, { steps: 6 });
    await route.fallback();
  });
  await adjusting.getByRole('searchbox', { name: 'Find a place' }).fill('Toledo');
  const result = page.waitForResponse('**/api/v1/map/places?*');
  await adjusting.getByRole('button', { name: 'Find', exact: true }).click();
  await result;
  await expect(adjusting.getByRole('button', { name: 'Find', exact: true })).toBeEnabled();
  await expect(adjusting).not.toContainText('Toledo, Castile-La Mancha, Spain');
}

test('moves a pin by dragging, clicking and arrow keys, and Cancel goes back to its card', async ({ page }) => {
  await editable(page);
  await openMap(page);
  await adjustEli(page);
  const adjusting = dialog(page, 'Adjust pin');
  const save = adjusting.getByRole('button', { name: 'Save' });
  await expect(adjusting).toContainText('40.4168, -3.7038');
  await expect(save).toBeDisabled();
  // The pin takes the theme's color, not MapLibre's.
  const fill = () => marker(page).locator('svg > g > g').nth(1).evaluate((group) => getComputedStyle(group).fill);
  const accent = await page.evaluate(() => {
    const probe = document.body.appendChild(document.createElement('span'));
    probe.style.color = 'var(--accent-blue)';
    const { color } = getComputedStyle(probe);
    probe.remove();
    return color;
  });
  expect(await fill()).toBe(accent);

  // A click on the pin itself leaves it.
  const start = await corner(page);
  await marker(page).click();
  await expect(save).toBeDisabled();
  expect(await offBy(page, start)()).toBeLessThan(1);

  // A drag moves it by as far as the pointer went, so the release isn't also a map click.
  const box = (await marker(page).boundingBox())!;
  await dragDuringSearch(page, box);
  await page.mouse.up();
  await expect.poll(offBy(page, { x: start.x + 60, y: start.y + 30 })).toBeLessThan(1.5);
  await expect(save).toBeEnabled();

  // Dragged out and back, it stays there rather than jumping to the pointer.
  const dropped = await corner(page);
  const held = (await marker(page).boundingBox())!;
  const grip = { x: held.x + held.width / 2, y: held.y + 8 };
  await page.mouse.move(grip.x, grip.y);
  await page.mouse.down();
  await page.mouse.move(grip.x + 80, grip.y + 20, { steps: 5 });
  await page.mouse.move(grip.x, grip.y, { steps: 5 });
  await page.mouse.up();
  await expect.poll(offBy(page, dropped)).toBeLessThan(1.5);

  // A click on the map puts the pin's tip there and focuses it.
  const map = (await adjusting.getByRole('region', { name: 'Map for the pin' }).boundingBox())!;
  await page.mouse.click(map.x + 100, map.y + 100);
  await expect.poll(offBy(page, { x: map.x + 100 - box.width / 2, y: map.y + 100 - box.height / 2 - 14 })).toBeLessThan(1.5);

  await expect(marker(page)).toBeFocused();

  // Arrow keys move the pin and leave the map where it is.
  const clicked = await corner(page);
  await page.keyboard.press('ArrowRight');
  await expect.poll(offBy(page, { x: clicked.x + 1, y: clicked.y })).toBeLessThan(0.6);
  await page.keyboard.press('Shift+ArrowDown');
  await expect.poll(offBy(page, { x: clicked.x + 1, y: clicked.y + 10 })).toBeLessThan(0.6);

  await adjusting.getByRole('button', { name: 'Cancel' }).click();
  await expect(adjusting).toHaveCount(0);
  await expect(pin(page, eli.display_name)).toBeFocused();
  await expect(card(page)).toContainText(eli.display_name);
});

test('opens at the latest pin and wraps moves across 180 degrees', async ({ page }) => {
  await editable(page);
  await openMap(page);
  await page.route('**/api/v1/map/people', (route) => route.fulfill({
    json: { people: [{ ...eli, longitude: 180 }], unplaced: [] },
  }));
  await adjustEli(page);
  const adjusting = dialog(page, 'Adjust pin');
  await expect(adjusting).toContainText('40.4168, 180.0000');
  await marker(page).press('Shift+ArrowRight');
  await expect(adjusting).toContainText(/40\.4168, -179\./);
  const map = (await adjusting.getByRole('region', { name: 'Map for the pin' }).boundingBox())!;
  await page.mouse.click(map.x + map.width / 2 + 80, map.y + 100);
  await expect(adjusting).toContainText(/, -177\./);
});

test('keeps the zoom after a save and shows the person at the new spot', async ({ page }) => {
  await editable(page);
  await openMap(page);
  const before = await savedZoom(page);
  await adjustEli(page);
  const adjusting = dialog(page, 'Adjust pin');
  await adjusting.getByRole('searchbox', { name: 'Find a place' }).fill('Toledo');
  await page.keyboard.press('Enter');
  await expect(adjusting).toContainText('Toledo, Castile-La Mancha, Spain');
  await expect(adjusting).toContainText('39.8628, -4.0273');
  await adjusting.getByRole('button', { name: 'Save' }).click();

  await expect(page.getByRole('dialog')).toHaveCount(0);
  await expect(card(page)).toContainText(eli.display_name);
  await expect(card(page).getByRole('button', { name: 'Open person' })).toBeFocused();
  await expectCardInside(page);
  await expect.poll(() => savedZoom(page)).toBeCloseTo(before, 5);
  await expect.poll(() => page.evaluate(() => (JSON.parse(localStorage.getItem('msgvault.map.view')!) as number[])[0]!)).toBeCloseTo(-4.0273, 3);
});

async function conflictDuringSave(page: Page, route: Route) {
  if (route.request().method() !== 'PATCH') return route.fallback();
  const focused = await dialog(page, 'Adjust pin').getByLabel('Find a place').evaluate((field) => {
    field.focus();
    return document.activeElement === field;
  });
  await route.fulfill({ status: 409, json: { error: 'person_revision_conflict', message: 'stale' } });
  expect(focused).toBe(false);
}

test('keeps focus in the dialog when the person changed elsewhere', async ({ page }) => {
  await editable(page);
  await page.route('**/api/v1/people/*/profile', (route) => conflictDuringSave(page, route));
  await openMap(page);
  await adjustEli(page);
  const adjusting = dialog(page, 'Adjust pin');
  await marker(page).focus();
  // Enough big steps to take the pin past the edge, where the map follows it.
  for (let step = 0; step < 40; step++) await page.keyboard.press('Shift+ArrowRight');
  await expect.poll(async () => {
    const view = (await adjusting.getByRole('region', { name: 'Map for the pin' }).boundingBox())!;
    const box = (await marker(page).boundingBox())!;
    return box.x >= view.x && box.x + box.width <= view.x + view.width;
  }).toBe(true);

  await adjusting.getByRole('button', { name: 'Save' }).press('Enter');
  await expect(adjusting).toContainText('This person changed since you opened the dialog. Close it and try again.');
  await expect(adjusting.getByRole('heading', { name: 'Adjust pin' })).toBeFocused();
});

for (const screen of ['desktop', 'phone'] as const) {
  test(`${screen}: sets a location for someone who isn't on the map`, async ({ page }) => {
    if (screen === 'phone') await page.setViewportSize({ width: 390, height: 844 });
    await editable(page);
    await openMap(page);
    await page.getByRole('button', { name: '2 not on the map' }).click();
    const list = dialog(page, 'Not on the map');
    const set = list.getByRole('button', { name: 'Set location for Sam Example' });
    await set.click();
    const setting = dialog(page, 'Set location');
    await expect(setting).toContainText('No location yet');
    await expect(setting.getByRole('searchbox', { name: 'Find a place' })).toHaveValue('Madrid, Spain');

    // Esc clears the field first, then closes this dialog alone, back on the row's button.
    await setting.getByRole('searchbox', { name: 'Find a place' }).press('Escape');
    await expect(setting.getByRole('searchbox', { name: 'Find a place' })).toHaveValue('');
    await page.keyboard.press('Escape');
    await expect(setting).toHaveCount(0);
    await expect(set).toBeFocused();

    await set.click();
    await setting.getByRole('button', { name: 'Find' }).click();
    await expect(marker(page, 'Sam Example')).toBeVisible();
    // The dialog fits the screen, with its actions on it.
    await expect(setting.getByRole('button', { name: 'Save' })).toBeInViewport({ ratio: 1 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(page.viewportSize()!.width);
    await setting.getByRole('button', { name: 'Save' }).click();

    await expect(page.getByRole('dialog')).toHaveCount(0);
    await expect(card(page)).toContainText('Sam Example');
    await expect(card(page).getByRole('button', { name: 'Open person' })).toBeFocused();
    await expect(page.getByRole('button', { name: '1 not on the map' })).toBeVisible();
  });
}

for (const theme of ['light', 'dark'] as const) {
  test(`${theme} list and dialog have no axe violations`, async ({ page }) => {
    await editable(page);
    await openMap(page);
    await setKitTheme(page, theme);
    const clean = async () => expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
    await page.getByRole('button', { name: '2 not on the map' }).click();
    await clean();
    await dialog(page, 'Not on the map').getByRole('button', { name: 'Close' }).click();
    await adjustEli(page);
    await clean();
  });
}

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
