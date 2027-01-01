import { onTestFinished, vi } from 'vitest';

export function contactCardsResponse(written: number, omitted: number, skipped: number): Response {
  return new Response(written ? 'BEGIN:VCARD\r\nVERSION:4.0\r\nEND:VCARD\r\n' : '', {
    headers: {
      'Content-Type': 'text/vcard; charset=utf-8',
      'Content-Disposition': 'attachment; filename="msgvault-people-2027-01-01.vcf"',
      'X-Msgvault-Cards-Written': String(written),
      'X-Msgvault-Details-Omitted': String(omitted),
      'X-Msgvault-People-Skipped': String(skipped),
    },
  });
}

/** Collects the filename of each file the page saves. */
export function captureSaves(): string[] {
  const saved: string[] = [];
  const create = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:contact-cards');
  const revoke = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});
  const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
    saved.push(this.download);
  });
  onTestFinished(() => { create.mockRestore(); revoke.mockRestore(); click.mockRestore(); });
  return saved;
}
