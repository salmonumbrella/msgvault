import type { APIClient } from '../api/client';
import { clearPersonAttribute, setPersonAttribute } from '../api/generated/api/api';
import { errorMessage } from '../api/session.svelte';

// contactcadence.Presets is sent with Directory pages only.
export const CONTACT_LISTS = [
  { list: 'A', days: 21, label: 'Every 3 weeks' },
  { list: 'B', days: 60, label: 'Every 2 months' },
  { list: 'C', days: 180, label: 'Every 6 months' },
  { list: 'D', days: 365, label: 'Every year' },
] as const;

interface ContactListChange {
  id: number;
  days: number | null;
  expectedValueID?: number;
}

export async function writeContactLists(client: APIClient, changes: readonly ContactListChange[]): Promise<{
  undo: ContactListChange[];
  error: string | null;
}> {
  const undo: ContactListChange[] = [];
  try {
    for (const { id, days, expectedValueID } of changes) {
      const path = { id, slug: 'contact_frequency' };
      const expected = { expected_value_id: expectedValueID };
      const response = days === null
        ? await clearPersonAttribute(path, expected, client)
        : await setPersonAttribute(path, {
            ...expected, source: 'user', value: { type: 'integer', integer: days },
          }, undefined, client);
      if (!response.data) return { undo, error: errorMessage(response.error, 'Could not update contact list.') };
      // Undo only while the value we just wrote is current. Zero requires an empty slot.
      undo.push({
        id, days: response.data.superseded?.value.integer ?? null,
        expectedValueID: response.data.value?.id ?? 0,
      });
    }
  } catch (cause) {
    return { undo, error: errorMessage(cause, 'Could not update contact list.') };
  }
  return { undo, error: null };
}
