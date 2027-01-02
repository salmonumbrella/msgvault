import { expect, test, type Page } from '@playwright/test';
import { installDirectoryReviewArchive } from './e2e/fixtures/mixed-archive';
import { openPersonFacts } from './e2e/fixtures/person-facts';

const note = 'Met at a wedding with Sam, loves natural wine, birthday May 14, catch up every quarter, send the photos next Tuesday';

function item(id: number, proposal: Record<string, unknown>) {
  return { id, decision: 'pending', proposal: { quote_start: 0, quote_end: 1, ...proposal } };
}

async function installNoteCapture(page: Page): Promise<void> {
  await page.route(/\/api\/v1\/people\/42\/entries(?:\?.*)?$/, route => route.fulfill({ json: { total_count: 1, people: [], entries: [{
    id: 41, local_date: '2026-01-05', ordinal: 0, kind: 'note', body: note, author: 'user', source: 'user', person_ids: [42],
    created_at: '2026-01-05T12:00:00Z', updated_at: '2026-01-05T12:00:00Z',
  }] } }));
  await page.route(/\/api\/v1\/people\/42\/note-captures(?:\?.*)?$/, route => route.fulfill({ json: { captures: [{
    id: 5, person_id: 42, entry_id: 41, status: 'proposed', dropped_count: 2, created_at: '2026-01-05T12:00:00Z', items: [
      { ...item(1, { kind: 'date', date_kind: 'birthday', month: 5, day: 14, quote: 'birthday May 14' }), current_value: '--05-15' },
      item(2, { kind: 'category', value: 'Natural wine', quote: 'loves natural wine' }),
      item(3, { kind: 'reminder', title: 'Send the photos', due_date: '2026-01-13', quote: 'send the photos next Tuesday' }),
      item(4, { kind: 'contact_frequency', days: 90, quote: 'catch up every quarter' }),
      item(5, { kind: 'mention', value: 'Sam', quote: 'with Sam' }),
    ],
  }] } }));
}

test('Capture details fits a phone, and Escape closes the picker before the dialog', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await installDirectoryReviewArchive(page);
  await installNoteCapture(page);
  await page.goto('/?explore=' + encodeURIComponent(JSON.stringify({ workspace: 'relationships', directoryPersonID: 42 })));
  await page.getByRole('radio', { name: 'Details', exact: true }).click();
  const actions = page.getByRole('button', { name: /^Actions for note from/ });
  await actions.click();
  await page.getByRole('menuitem', { name: 'Capture details' }).click();
  const dialog = page.getByRole('dialog', { name: 'Capture details' });
  await expect(dialog.getByRole('button', { name: 'Save selected (4)' })).toBeVisible();

  const pane = dialog.locator('.dialog-content');
  expect(await pane.evaluate(element => element.scrollWidth - element.clientWidth)).toBe(0);
  const day = await dialog.getByRole('spinbutton', { name: 'Birthday day' }).boundingBox();
  const month = await dialog.getByRole('combobox', { name: 'Birthday month' }).boundingBox();
  const year = await dialog.getByRole('spinbutton', { name: 'Birthday year' }).boundingBox();
  // A number field's input sits inside its border, so allow for that.
  expect(Math.max(Math.abs(day!.y - month!.y), Math.abs(year!.y - month!.y))).toBeLessThan(4);

  await dialog.getByRole('button', { name: /Who is Sam\?/ }).click();
  const search = page.getByRole('combobox', { name: /Who is Sam\?/ });
  await expect(search).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(search).toBeHidden();
  await expect(dialog).toBeVisible();

  await page.keyboard.press('Escape');
  await expect(dialog).toBeHidden();
  await expect(actions).toBeFocused();
});
