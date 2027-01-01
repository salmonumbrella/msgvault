import { expect, test, type Locator, type Page } from '@playwright/test';
import { view } from '../src/lib/components/shell/fixtures.test-support';
import { batch } from '../src/lib/deletions/fixtures.test-support';
import { stubOperationStatus } from './kit-ui';

type Insets = { top: number; right: number; bottom: number; left: number };

const portrait: Insets = { top: 47, right: 0, bottom: 34, left: 0 };
const landscape: Insets = { top: 24, right: 59, bottom: 21, left: 59 };

test.use({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });

test.beforeEach(async ({ page }) => {
  await page.route('**/api/session', (route) => route.fulfill({ json: { auth_mode: 'loopback', https: false, plain_http_warning: false } }));
  await page.route('**/api/v1/settings', (route) => route.fulfill({ json: { settings: [], pending_restart: false } }));
  await page.route('**/api/v1/explore', (route) => route.fulfill({ json: { rows: [], total_count: 0, cache_revision: 'phone-shell', search_provenance: {} } }));
  await page.route('**/api/v1/saved-views', (route) => route.fulfill({ json: { saved_views: [] } }));
  await page.route('**/api/v1/sources/status', (route) => route.fulfill({ json: { sources: [] } }));
  await stubOperationStatus(page);
});

/** Gives the page the cutouts of a notched phone, as env(safe-area-inset-*) reports them. */
async function setSafeAreas(page: Page, insets: Insets): Promise<void> {
  const session = await page.context().newCDPSession(page);
  await session.send('Emulation.setSafeAreaInsetsOverride', { insets });
}

async function expectClearOfCutouts(page: Page, control: Locator, insets: Insets): Promise<void> {
  await expect(control).toBeVisible();
  // A short screen scrolls the sidebar, so bring the control to where a tap would find it.
  await control.evaluate((element) => element.scrollIntoView({ block: 'nearest', inline: 'nearest' }));
  const box = (await control.boundingBox())!;
  const { width, height } = page.viewportSize()!;
  expect.soft(box.x, `${control} left`).toBeGreaterThanOrEqual(insets.left);
  expect.soft(box.y, `${control} top`).toBeGreaterThanOrEqual(insets.top);
  expect.soft(box.x + box.width, `${control} right`).toBeLessThanOrEqual(width - insets.right);
  expect.soft(box.y + box.height, `${control} bottom`).toBeLessThanOrEqual(height - insets.bottom);
}

test('the page behind the shell stays still', async ({ page }) => {
  await page.goto('/?workspace=everything');
  await expect(page.locator('.app-shell')).toBeVisible();
  await expect(page.locator('meta[name="viewport"]')).toHaveAttribute('content', /viewport-fit=cover, interactive-widget=resizes-content/);
  await expect(page.locator('html')).toHaveCSS('overscroll-behavior-y', 'none');
});

test('the shell keeps its first and last controls clear of the cutouts', async ({ page }) => {
  // A large phone on its side: 932px wide, but only 814px between the cutouts, so it gets the drawer.
  await page.setViewportSize({ width: 932, height: 430 });
  await setSafeAreas(page, landscape);
  await page.goto('/?workspace=everything');
  await expectClearOfCutouts(page, page.getByRole('button', { name: 'Open navigation' }), landscape);

  // Wide enough between the cutouts for the sidebar, which fills the shell from top to bottom.
  await page.setViewportSize({ width: 1024, height: 430 });
  const sidebar = page.getByRole('complementary', { name: 'Sidebar' });
  await expectClearOfCutouts(page, sidebar.getByRole('button', { name: 'Collapse sidebar' }), landscape);
  await expectClearOfCutouts(page, sidebar.getByRole('button', { name: 'Help', exact: true }), landscape);
  await expectClearOfCutouts(page, page.getByRole('button', { name: 'Display', exact: true }), landscape);
});

test('the navigation drawer keeps its controls clear of the cutouts', async ({ page }) => {
  await page.setViewportSize({ width: 844, height: 390 });
  await setSafeAreas(page, landscape);
  await page.goto('/?workspace=everything');
  await page.getByRole('button', { name: 'Open navigation' }).click();
  const drawer = page.getByRole('dialog', { name: 'Navigation' });
  await expect(drawer.getByRole('button', { name: 'Help', exact: true })).toBeVisible();
  for (const button of await drawer.locator('button:visible').all()) {
    await expectClearOfCutouts(page, button, landscape);
  }
});

test('a side panel keeps its header and footer controls clear of the cutouts', async ({ page }) => {
  const staged = batch('batch-1', 'pending', 1);
  await page.route('**/api/v1/deletions', (route) => route.fulfill({ json: { manifests: [staged] } }));
  await page.route('**/api/v1/deletions/batch-1', (route) => route.fulfill({ json: { ...staged, account: 'archive@example.com' } }));
  await page.setViewportSize({ width: 844, height: 390 });
  await setSafeAreas(page, landscape);
  await page.goto('/?workspace=deletions');
  await page.getByRole('table', { name: 'Staged deletions' }).getByRole('row').nth(1).click();
  const panel = page.locator('.side-panel');
  await expectClearOfCutouts(page, panel.getByRole('button', { name: 'Close', exact: true }), landscape);
  await expectClearOfCutouts(page, panel.getByRole('button', { name: 'Cancel batch' }), landscape);
});

test('the tab bar opens a section in one tap, clear of the cutouts', async ({ page }) => {
  await page.route('**/api/v1/relationships', (route) => route.fulfill({ json: { rows: [], total_count: 0, cache_revision: 'phone-shell' } }));
  await setSafeAreas(page, portrait);
  await page.goto('/?workspace=everything');
  const bar = page.getByRole('navigation', { name: 'Tab bar' });
  await expect(bar.getByRole('button')).toHaveCount(5);
  for (const tab of await bar.getByRole('button').all()) await expectClearOfCutouts(page, tab, portrait);
  const box = (await bar.boundingBox())!;
  expect(box.y + box.height).toBe(844);

  await bar.getByRole('button', { name: 'Timeline' }).tap();
  await expect(page.getByRole('main', { name: 'Timeline' })).toBeVisible();

  const people = bar.getByRole('button', { name: 'People' });
  await people.tap();
  await expect(page.getByRole('main', { name: 'People' })).toBeVisible();
  const filter = page.getByRole('searchbox', { name: 'Filter people' });
  await filter.focus();
  await expect(bar).toBeHidden();
  // With the bar out of the way, the shell keeps the home indicator clear.
  const column = (await page.locator('.app-column').boundingBox())!;
  expect(column.y + column.height).toBe(844 - portrait.bottom);

  // Back with the filter focused hands focus to the drawer opener, so the bar returns.
  const opener = page.getByRole('button', { name: 'Open navigation' });
  await page.goBack();
  await expect(opener).toBeFocused();
  await expect(bar).toBeVisible();

  // Zoomed in on its side, a phone is this narrow and keeps its side cutouts. The shell pads them,
  // so the bar has room for every label.
  await page.setViewportSize({ width: 408, height: 844 });
  await setSafeAreas(page, { ...portrait, left: 44, right: 44 });
  const labels = bar.locator('.kit-bottom-nav__label');
  await expect(labels).toHaveCount(5);
  const clipped = await labels.evaluateAll((spans) => spans.filter((span) => span.scrollWidth > span.clientWidth).map((span) => span.textContent));
  expect(clipped).toEqual([]);

  // On its side the phone is wider than the bar's 640px.
  await page.setViewportSize({ width: 844, height: 390 });
  await expect(bar).toHaveCount(0);
});

test('Login clears the top cutout', async ({ page }) => {
  await page.route('**/api/session', (route) => route.fulfill({ json: { auth_mode: 'required', https: true, plain_http_warning: false } }));
  await setSafeAreas(page, portrait);
  await page.goto('/');
  await expectClearOfCutouts(page, page.locator('.boot-screen__brand'), portrait);
});

test('dialogs keep their controls clear of the cutouts', async ({ page }) => {
  // Loaded without a blob, so the viewer shows its header and footer and reads no content.
  const file = { id: 1, message_id: 1, conversation_id: 1, filename: 'notes.txt', mime_type: 'text/plain', size_bytes: 12, content_state: 'missing_blob', content_available: false };
  await page.route('**/api/v1/files/1', (route) => route.fulfill({ json: file }));
  await page.route('**/api/v1/files/search', (route) => route.fulfill({ json: {
    files: [{ ...file, key: 'file:1', entry_key: 'message:1', occurred_at: '2026-07-18T12:00:00Z', source_id: 1, source_type: 'synthetic', source_identifier: 'archive@example.com', containing_title: 'Synthetic item', mime_family: 'text' }],
    total_count: 1, cache_revision: 'phone-shell', search_provenance: {}
  } }));
  const open = (state: object) => page.goto(`/?explore=${encodeURIComponent(JSON.stringify(state))}`);
  const viewer = page.getByRole('dialog', { name: 'View notes.txt' });

  // A full-height dialog, then one pinned to the top, under the status bar.
  await setSafeAreas(page, portrait);
  await open({ workspace: 'files', selectedRow: 'file:1' });
  await expectClearOfCutouts(page, viewer.getByRole('button', { name: 'Close file viewer' }), portrait);
  await page.goto('/?workspace=sources');
  await page.getByRole('button', { name: 'Sync history' }).click();
  await expectClearOfCutouts(page, page.getByRole('dialog').getByRole('button', { name: 'Close', exact: true }), portrait);

  // Wide dialogs, beside the cutouts of a phone on its side.
  await page.setViewportSize({ width: 844, height: 390 });
  await setSafeAreas(page, landscape);
  await open({ workspace: 'files', selectedRow: 'file:1' });
  await expectClearOfCutouts(page, viewer.getByRole('button', { name: 'Close file viewer' }), landscape);
  await expectClearOfCutouts(page, viewer.getByRole('button', { name: 'Download notes.txt' }), landscape);
  await open({ workspace: 'everything', selectedRow: 'archive-meeting:5' });
  await expectClearOfCutouts(page, page.getByRole('button', { name: 'Close archived meeting' }), landscape);

  // A narrower phone on its side, where the cutouts leave less room than keyboard help asks for.
  const narrow = { ...landscape, left: 48, right: 48 };
  await page.setViewportSize({ width: 740, height: 360 });
  await setSafeAreas(page, narrow);
  await page.goto('/?workspace=everything');
  await page.getByRole('button', { name: 'Open navigation' }).click();
  await page.getByRole('button', { name: 'Help', exact: true }).click();
  const help = page.getByRole('dialog', { name: 'Keyboard shortcuts' });
  await expectClearOfCutouts(page, help.getByRole('button', { name: 'Close', exact: true }), narrow);
});

test('a flash message shows below the top cutout', async ({ page }) => {
  await page.route('**/api/v1/saved-views', (route) => route.fulfill({ json: { saved_views: [view(3, 'Project notes')] } }));
  await page.route('**/api/v1/saved-views/3', (route) => route.fulfill({ status: 500, json: { error: 'synthetic', message: 'Synthetic failure' } }));
  await setSafeAreas(page, portrait);
  await page.goto('/?workspace=everything');
  await page.getByRole('button', { name: 'Open navigation' }).click();
  await page.getByRole('button', { name: 'Project notes actions' }).click();
  await page.getByRole('menuitem', { name: 'Delete' }).click();
  await expectClearOfCutouts(page, page.locator('.kit-flash-stack'), portrait);
});

test('a tall menu opens between the cutouts', async ({ page }) => {
  await setSafeAreas(page, portrait);
  await page.goto('/?workspace=files');
  await page.getByRole('button', { name: 'View', exact: true }).click();
  const menu = page.getByRole('menu');
  await expectClearOfCutouts(page, menu, portrait);
});
