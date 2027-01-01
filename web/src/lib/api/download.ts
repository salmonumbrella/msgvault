import type { APIClient } from './client';
import { exportPeopleVCards, getCLIMessageRaw } from './generated/api/api';

function saveBlob(data: Blob, filename: string): void {
  const objectURL = URL.createObjectURL(data);
  try {
    const anchor = document.createElement('a');
    anchor.href = objectURL;
    anchor.download = filename;
    anchor.click();
  } finally {
    URL.revokeObjectURL(objectURL);
  }
}

export async function downloadRawMessage(client: APIClient, messageID: number, filename: string): Promise<void> {
  const { data, response } = await getCLIMessageRaw({ id: String(messageID) }, client);
  if (!response.ok || data === undefined) throw new Error('The original message isn’t available.');
  saveBlob(data, filename);
}

/**
 * Saves the contact file for the given people, or for everybody without IDs. Returns the line `person export`
 * prints. A file with no cards is not saved, and the line says so.
 */
export async function downloadContactCards(client: APIClient, personIDs?: number[]): Promise<string> {
  const failure = 'Could not download contact cards.';
  const { data, error, response } = await exportPeopleVCards(personIDs && { ids: personIDs.join(',') }, client);
  if (!response.ok || data === undefined) throw new Error(error?.message ?? failure);
  const count = (header: string, one: string, many: string) => {
    const value = response.headers.get(header) ?? '';
    if (!/^\d+$/.test(value)) throw new Error(failure);
    return { value: Number(value), text: `${value} ${value === '1' ? one : many}` };
  };
  const written = count('X-Msgvault-Cards-Written', 'card', 'cards');
  const omitted = count('X-Msgvault-Details-Omitted', 'detail', 'details');
  const skipped = count('X-Msgvault-People-Skipped', 'person', 'people');
  const line = `${written.text} written, ${omitted.text} left out, ${skipped.text} skipped.`;
  if (written.value === 0) return `${line} No file was saved.`;
  const filename = /filename="([^"]+)"/.exec(response.headers.get('Content-Disposition') ?? '')?.[1];
  saveBlob(data, filename ?? 'msgvault-people.vcf');
  return line;
}
