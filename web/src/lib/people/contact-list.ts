import type { APIClient } from '../api/client';
import { clearPersonAttribute, listDirectoryPeople, listPersonAttributes, setPersonAttribute } from '../api/generated/api/api';
import { errorMessage } from '../api/session.svelte';

const universal_id = '34b52841-dcf5-40c6-a24e-628b049e85b2';

export async function loadContactList(client: APIClient, id: number, label: string, signal: AbortSignal) {
  const options = { ...client, signal };
  const [attributes, directory] = await Promise.all([
    listPersonAttributes({ id }, { universal_id }, options),
    listDirectoryPeople({ limit: 1 }, options),
  ]);
  const frequency = attributes.data?.attributes[0];
  if (!frequency || !directory.data?.cadence_presets) throw new Error("Couldn't load contact lists");
  const current = frequency.current[0];
  const days = current?.value.integer ?? null;
  const path = { id, slug: frequency.definition.slug };

  async function write(next: number | null, expected_value_id: number, undo: boolean) {
    const { data, error, response } = next === null
      ? await clearPersonAttribute(path, { expected_value_id }, client)
      : await setPersonAttribute(path, { value: { type: 'integer', integer: next }, expected_value_id }, {}, client);
    if (response.status === 409 || response.status === 404) {
      throw new Error(undo
        ? `${label}'s contact list changed since, so nothing was undone.`
        : `${label}'s contact list changed. Open it again to see the current list.`);
    }
    if (!data) throw new Error(errorMessage(error, "Couldn't change the contact list"));
    return data.value?.id ?? 0;
  }

  async function change(next: number | null): Promise<(() => Promise<unknown>) | undefined> {
    if (days === next) return;
    const written = await write(next, current?.id ?? 0, false);
    return () => write(days, written, true);
  }

  return { presets: directory.data.cadence_presets, days, change };
}
