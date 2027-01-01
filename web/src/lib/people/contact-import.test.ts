import { describe, expect, it } from 'vitest';
import { isContactCard, leftOutText, reportLines } from './contact-import';

const counts = { created: 0, with_history: 0, matched: 0, review: 0, failed: 0, skipped: 0 };

describe('reportLines', () => {
  it('counts new people with conversations among the new and drops zero lines', () => {
    expect(reportLines({ ...counts, created: 2, with_history: 1 }).map((line) => line.text))
      .toEqual(['3 new people', '1 of them with past conversations']);
  });

  it('uses singular and plural wording and sums the details left out', () => {
    expect(reportLines({ ...counts, created: 1, matched: 1, review: 1, failed: 1, skipped: 3 }, [
      { kind: 'phone', reason: 'value', count: 1 },
    ]).map((line) => line.text)).toEqual([
      '1 new person', '1 matched a saved person', '1 to review', '1 could not be imported', '3 skipped', '1 detail left out',
    ]);
    expect(reportLines({ ...counts, matched: 2 }, [
      { kind: 'phone', reason: 'value', count: 10 },
      { kind: 'note', reason: 'kept', count: 2 },
    ]).map((line) => line.text)).toEqual(['2 matched saved people', '12 details left out']);
  });
});

describe('leftOutText', () => {
  it('says why a detail was left out', () => {
    expect(leftOutText({ kind: 'email', reason: 'metadata', count: 1 })).toBe('1 email: label or preferred mark not saved');
    expect(leftOutText({ kind: 'job', reason: 'ambiguous', count: 2 })).toBe('2 job: matches more than one person or organization');
    expect(leftOutText({ kind: 'job title', reason: 'unsupported', count: 1 })).toBe('1 job title: not supported yet');
  });
});

describe('isContactCard', () => {
  it.each([
    ['ada.vcf', 'application/octet-stream', true],
    ['ADA.VCF', '', true],
    ['contact_1.vcard', 'application/octet-stream', true],
    ['attachment', 'text/vcard; charset=utf-8', true],
    ['', 'Text/X-vCard', true],
    ['ada.pdf', 'application/pdf', false],
    ['ada.vcf.zip', 'application/zip', false],
    ['CL.loc.vcf', 'text/vcard', true],
    ['place.vcf', 'text/x-vlocation', false],
    ['place', 'text/x-vlocation', false],
  ])('%s typed %s: %s', (filename, mimeType, card) => {
    expect(isContactCard(filename, mimeType)).toBe(card);
  });
});
