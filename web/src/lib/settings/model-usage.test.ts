import { expect, it } from 'vitest';
import { durationText, moneyText, tokensText } from './model-usage';

it('keeps small charges readable and never turns a missing value into zero', () => {
  expect(moneyText(12_345_678)).toMatch(/\$12\.35$/);
  expect(moneyText(15_342)).toMatch(/\$0\.0153$/);
  expect(moneyText(1)).toMatch(/\$0\.000001$/);
  expect(moneyText(null)).toBe('No cost recorded');
  expect(tokensText(null, null)).toBe('Not recorded');
  expect(durationText(null)).toBe('—');
  expect(durationText(850)).toBe('850 ms');
});
