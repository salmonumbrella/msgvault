import { foldText, type PaletteCommand } from '@kenn-io/kit-ui';
import CalendarClock from '@lucide/svelte/icons/calendar-clock';
import CircleOff from '@lucide/svelte/icons/circle-off';
import Plus from '@lucide/svelte/icons/plus';
import UsersRound from '@lucide/svelte/icons/users-round';
import type { APIClient } from '../api/client';
import { addPersonGroupMembers, createPersonGroup, removePersonGroupMembers } from '../api/generated/api/api';
import { errorMessage } from '../api/session.svelte';
import { cadenceInterval } from '../directory/labels';
import type { loadContactList } from '../people/contact-list';
import { exact, type FacetValue } from './facets';
import { notice, type PalettePerson } from './people-palette';

// The rows of the two pickers, Add to group and Keep in touch, and what choosing one writes.

type ContactList = Awaited<ReturnType<typeof loadContactList>>;

/** What a write from the palette did, and how to take it back. */
export interface Outcome {
  message: string;
  undo?: () => Promise<Outcome>;
}

const GROUP_ID = 'add:';
const NEW_GROUP_ID = 'add:new';
const LIST_ID = 'list:';
const STOP_ID = 'list:stop';

/** `values` are the groups matching `name`; `stale` says they answer earlier text. */
export function groupRows(values: FacetValue[], name: string, stale: boolean, busy: boolean): PaletteCommand[] {
  const disabled = stale || busy;
  const rows: PaletteCommand[] = values.slice(0, 20).map(({ facet, label }) =>
    ({ id: `${GROUP_ID}${facet.value}`, label, icon: UsersRound, disabled, keepOpen: true }));
  if (name && !stale && !values.some(({ label }) => exact(label) === exact(name))) {
    rows.push({ id: NEW_GROUP_ID, label: `Create group "${name}"`, icon: Plus, disabled, keepOpen: true });
  }
  return rows.length || stale ? rows : [notice('Type a name to create the first group')];
}

export function listRows({ presets, days }: ContactList, typed: string, disabled: boolean): PaletteCommand[] {
  const rows: PaletteCommand[] = presets.map((preset) => ({
    id: `${LIST_ID}${preset.days}`,
    label: `List ${preset.list}${preset.days === days ? ' · Current' : ''}`,
    description: cadenceInterval(preset.days),
    icon: CalendarClock,
    disabled,
    keepOpen: true,
  }));
  if (days !== null) {
    rows.push({ id: STOP_ID, label: 'Stop', description: 'No contact list', icon: CircleOff, disabled, keepOpen: true });
  }
  const wanted = foldText(typed.trim());
  const matched = rows.filter((row) => foldText(`${row.label} ${row.description}`).includes(wanted));
  return matched.length ? matched : [notice('No contact list matches')];
}

/** Writes what a chosen row says. `name` is the typed text, and `list` is set for a contact list row. */
export function pickRow(
  client: APIClient, row: PaletteCommand, person: PalettePerson, name: string, list?: ContactList,
): Promise<Outcome> {
  if (row.id === NEW_GROUP_ID) return createGroupWith(client, name, person);
  if (row.id.startsWith(GROUP_ID)) return addToGroup(client, Number(row.id.slice(GROUP_ID.length)), row.label, person);
  return putOnContactList(list!, row.id === STOP_ID ? null : Number(row.id.slice(LIST_ID.length)), person);
}

async function addToGroup(client: APIClient, groupId: number, group: string, person: PalettePerson): Promise<Outcome> {
  const { data, error } = await addPersonGroupMembers({ groupId }, { person_ids: [person.id] }, client);
  if (!data) throw new Error(errorMessage(error, "Couldn't add to the group"));
  const added = data.added_person_ids;
  if (!added.length) return { message: `${person.label} is already in ${group}` };
  return {
    message: `Added ${person.label} to ${group}`,
    undo: async () => {
      const { data, error } = await removePersonGroupMembers({ groupId }, { person_ids: added }, client);
      if (!data) throw new Error(errorMessage(error, "Couldn't undo"));
      return {
        message: data.removed_person_ids.length
          ? `Removed ${person.label} from ${group}`
          : `${person.label} is already out of ${group}`,
      };
    },
  };
}

async function createGroupWith(client: APIClient, name: string, person: PalettePerson): Promise<Outcome> {
  const { data, error } = await createPersonGroup({ name }, client);
  if (!data) throw new Error(errorMessage(error, "Couldn't create the group"));
  return addToGroup(client, data.id, data.name, person);
}

/** `days` is the chosen list's interval, or null for Stop. */
async function putOnContactList({ presets, change }: ContactList, days: number | null, { label }: PalettePerson): Promise<Outcome> {
  const list = presets.find((preset) => preset.days === days);
  const undo = await change(days);
  if (!undo) return { message: `${label} is already on List ${list!.list}` };
  return {
    message: list
      ? `${label} is on List ${list.list}, ${cadenceInterval(list.days).toLowerCase()}`
      : `Stopped keeping in touch with ${label}`,
    undo: async () => {
      await undo();
      return { message: `Undone: ${label}'s contact list is as it was` };
    },
  };
}
