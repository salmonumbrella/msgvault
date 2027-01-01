import { expect, it } from 'vitest';
import { durationText, moneyText } from './model-usage';

it('keeps small charges and short durations readable', () => {
  expect(moneyText(12_345_678)).toMatch(/\$12\.35$/);
  expect(moneyText(15_342)).toMatch(/\$0\.0153$/);
  expect(moneyText(1)).toMatch(/\$0\.000001$/);
  expect(durationText(850)).toBe('850 ms');
});
