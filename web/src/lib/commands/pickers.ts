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

type ContactList = Awaited<ReturnType<typeof loadContactList>>;

/** What a write from the palette did, and how to take it back. */
export interface Outcome {
  message: string;
  undo?: () => Promise<Outcome>;
}

/** A picker's row, which carries the write that choosing it makes. */
export type PickerCommand = PaletteCommand & { pick: () => Promise<Outcome> };

/** `values` are the groups matching `name`; `stale` says they answer earlier text. */
export function groupRows(
  client: APIClient, person: PalettePerson, values: FacetValue[], name: string, stale: boolean,
): PaletteCommand[] {
  const rows: PickerCommand[] = values.slice(0, 20).map(({ facet, label }) => ({
    id: `add:${facet.value}`,
    label,
    icon: UsersRound,
    disabled: stale,
    pick: () => addToGroup(client, Number(facet.value), label, person),
  }));
  if (name && !stale && !values.some(({ label }) => exact(label) === exact(name))) {
    rows.push({ id: 'add:new', label: `Create group "${name}"`, icon: Plus, pick: () => createGroupWith(client, name, person) });
  }
  return rows.length || stale ? rows : [notice('Type a name to create the first group')];
}

export function listRows(person: PalettePerson, { presets, days, change }: ContactList, typed: string): PaletteCommand[] {
  const rows: PickerCommand[] = presets.map((preset) => ({
    id: `list:${preset.days}`,
    label: `List ${preset.list}`,
    description: cadenceInterval(preset.days),
    icon: CalendarClock,
    pick: () => putOnContactList(change, preset, person),
  }));
  if (days !== null) {
    rows.push({
      id: 'list:stop', label: 'Stop', description: 'No contact list', icon: CircleOff,
      pick: () => putOnContactList(change, undefined, person),
    });
  }
  const wanted = foldText(typed.trim());
  const matched = rows.filter((row) => foldText(`${row.label} ${row.description}`).includes(wanted));
  return matched.length ? matched : [notice('No contact list matches')];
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

/** `list` is the chosen list, or nothing for Stop. */
async function putOnContactList(
  change: ContactList['change'], list: ContactList['presets'][number] | undefined, { label }: PalettePerson,
): Promise<Outcome> {
  const undo = await change(list?.days ?? null);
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
