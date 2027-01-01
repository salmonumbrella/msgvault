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
}

export async function writeContactLists(client: APIClient, changes: readonly ContactListChange[]): Promise<{
  undo: ContactListChange[];
  already: number[];
  error: string | null;
}> {
  const undo: ContactListChange[] = [];
  const already: number[] = [];
  try {
    for (const { id, days } of changes) {
      const path = { id, slug: 'contact_frequency' };
      const response = days === null
        ? await clearPersonAttribute(path, undefined, client)
        : await setPersonAttribute(path, {
            source: 'user', value: { type: 'integer', integer: days },
          }, undefined, client);
      // Nothing to clear means the person is already on no list.
      const cleared = days === null && response.error?.error === 'attribute_value_not_found';
      if (!response.data && !cleared) return { undo, already, error: errorMessage(response.error, 'Could not update contact list.') };
      const previous = response.data?.superseded?.value.integer ?? null;
      if (previous === days) already.push(id);
      else undo.push({ id, days: previous });
    }
  } catch (cause) {
    return { undo, already, error: errorMessage(cause, 'Could not update contact list.') };
  }
  return { undo, already, error: null };
}
