import { foldText } from '@kenn-io/kit-ui';
import type { APIClient } from '../api/client';
import { listOrganizations, listPersonCategories, listPersonGroups } from '../api/generated/api/api';
import type { ListDirectoryPeopleParams } from '../api/generated/models';
import { RelationshipsHTTPRequestCadence as Cadence } from '../api/generated/models/relationshipsHTTPRequestCadence';
import { directoryDateBoundary } from '../directory/controller.svelte';
import { openedPeopleList, type ExploreURLState } from '../explore/models';
import { addDays } from '../timeline/format';

export type FacetField = 'company' | 'tag' | 'group' | 'touch' | 'contacted';
export interface Facet { field: FacetField; value: string; label: string }
export interface FacetValue { facet: Facet; label: string; description?: string }

export const FACET_FIELDS: ReadonlyArray<{ field: FacetField; label: string; hint: string }> = [
  { field: 'company', label: 'Company', hint: 'People at a specific organization' },
  { field: 'tag', label: 'Tag', hint: 'People with a specific tag' },
  { field: 'group', label: 'Group', hint: 'Members of a group' },
  { field: 'touch', label: 'Keep in touch', hint: 'People by contact list or due status' },
  { field: 'contacted', label: 'Last contact', hint: 'Lately (<30d) or long ago (>6m)' },
];

const touch = [
  { value: 'overdue', label: 'Overdue', cadence: Cadence.overdue },
  { value: 'due', label: 'Due', cadence: Cadence.due },
  { value: 'listed', label: 'On a contact list', cadence: Cadence.listed },
  { value: 'none', label: 'No contact list', cadence: Cadence.no_list },
];
const contacted = [
  { value: '<7d', label: 'In the last week' },
  { value: '<30d', label: 'In the last 30 days' },
  { value: '<90d', label: 'In the last 90 days' },
  { value: '>90d', label: 'More than 90 days ago' },
  { value: '>6m', label: 'More than 6 months ago' },
  { value: '>1y', label: 'More than a year ago' },
];
const range = /^([<>])([1-9]\d{0,2})([dwmy])$/;

function pill(field: FacetField, name: string, value = name): Facet {
  return { field, value, label: `${field}:${name}` };
}

// Consume open quotes through the end so a word inside a value can't become a second filter.
// Phones type curly quotes, capitals and a space after the colon by themselves.
const token = /(?<!\S)([a-z]+):(?:\s+(?![a-z]+:))?(?:["“”]([^"“”]*)(?:["“”]|$)|((?:["“”][^"“”]*["“”])?\S*))(\s+|$)/gi;
const fieldNamed = (name: string) => FACET_FIELDS.find(item => item.field === name.toLowerCase())?.field;
// Exact but for case, as the store compares names: in NFC, with ß as ss and dotless ı apart from i.
export const exact = (text: string) =>
  text.normalize('NFC').toLowerCase().replace(/[^ı]+/gu, (s) => s.toUpperCase().toLowerCase());

export function takeFacets(text: string, groups: readonly FacetValue[] = []) {
  const facets: Facet[] = [];
  let held = false;
  const rest = text.replace(token, (whole, name, quoted, bare, space) => {
    const field = fieldNamed(name);
    let value = (quoted ?? bare).trim();
    // Filters after a group that has no answer yet wait for it, so pills keep the typed order.
    if (held || !space || !field || !value) return whole;
    if (field === 'group') {
      const folded = groups.filter(item => foldText(item.label) === foldText(value));
      const group = folded.length === 1 ? folded[0] : folded.find(item => exact(item.label) === exact(value));
      held = !group;
      if (!group) return whole;
      facets.push(group.facet);
    } else {
      if (field === 'touch' || field === 'contacted') value = value.toLowerCase();
      if (field === 'touch' && !touch.some(item => item.value === value)) return whole;
      if (field === 'contacted' && !range.test(value)) return whole;
      facets.push(pill(field, value));
    }
    return '';
  });
  return { facets, rest };
}

// After takeFacets, a finished token left in the text needs a correction.
export function typedFacet(text: string) {
  for (const match of text.matchAll(token)) {
    const field = fieldNamed(match[1]!);
    const partial = match[2] ?? match[3]!;
    // An empty filter with more typed after it was left behind.
    if (field && (partial || !match[4])) return {
      field, partial, finished: !!match[4] && !!partial.trim(),
      rest: text.slice(0, match.index) + text.slice(match.index + match[0].length),
    };
  }
  return null;
}

export async function facetValues(client: APIClient, field: FacetField, partial: string, signal: AbortSignal): Promise<FacetValue[]> {
  const values = await matchingValues(client, field, partial, signal);
  // Enter picks the first row: an exact value or label goes first, then one that is exact but for accents.
  const misses = ({ facet, label }: FacetValue) => [exact, foldText].filter(fold =>
    ![label, facet.label.slice(field.length + 1)].some(text => fold(text) === fold(partial.trim()))).length;
  return values.sort((a, b) => misses(a) - misses(b));
}

async function matchingValues(client: APIClient, field: FacetField, partial: string, signal: AbortSignal): Promise<FacetValue[]> {
  const options = { ...client, signal };
  const matches = (text: string) => foldText(text).includes(foldText(partial.trim()));
  if (field === 'company') {
    const { data } = await listOrganizations({ q: partial, limit: 20 }, options);
    if (!data) throw new Error("Couldn't load organizations");
    return data.organizations.map(({ name }) => ({ facet: pill(field, name), label: name }));
  }
  if (field === 'group') {
    const { data } = await listPersonGroups(options);
    if (!data) throw new Error("Couldn't load groups");
    return data.groups.filter(group => matches(group.name)).map(({ id, name }) => ({
      facet: pill(field, name, String(id)), label: name,
    }));
  }
  if (field === 'tag') {
    const { data } = await listPersonCategories(options);
    if (!data) throw new Error("Couldn't load tags");
    return data.categories.filter(tag => matches(tag.value)).map(({ value, person_count }) => ({
      facet: pill(field, value), label: value, description: `${person_count} ${person_count === 1 ? 'person' : 'people'}`,
    }));
  }
  return (field === 'touch' ? touch : contacted)
    .filter(item => matches(item.value) || matches(item.label))
    .map(({ value, label }) => ({ facet: pill(field, value), label }));
}

function contactDay(today: string, amount: number, unit: string): string {
  if (unit === 'd' || unit === 'w') return addDays(today, -amount * (unit === 'w' ? 7 : 1));
  const date = new Date(today);
  const day = date.getUTCDate();
  // Land on the last day of the target month before restoring the original day.
  date.setUTCMonth(date.getUTCMonth() - amount * (unit === 'y' ? 12 : 1) + 1, 0);
  date.setUTCDate(Math.min(day, date.getUTCDate()));
  return date.toISOString().slice(0, 10);
}

export function directoryFilters(facets: readonly Facet[], today: string): ListDirectoryPeopleParams {
  const filters: ListDirectoryPeopleParams = {};
  for (const { field, value } of facets) {
    switch (field) {
      case 'company': filters.organization = value; break;
      case 'tag': filters.category = value; break;
      case 'group': filters.group = Number(value); break;
      case 'touch': filters.cadence = touch.find(item => item.value === value)?.cadence; break;
      case 'contacted': {
        const match = range.exec(value);
        if (!match) break;
        const day = contactDay(today, Number(match[2]), match[3]!);
        // Both Directory endpoints are inclusive: `<` keeps the cutoff day, `>` leaves it out.
        if (match[1] === '<') filters.last_contact_after = directoryDateBoundary(day, false);
        else filters.last_contact_before = directoryDateBoundary(addDays(day, -1), true);
      }
    }
  }
  return filters;
}

export function peopleListState(facets: readonly Facet[], text: string, today: string): Partial<ExploreURLState> | null {
  const filters = directoryFilters(facets, today);
  if (filters.cadence) return null;
  return {
    ...openedPeopleList, relationshipSaved: true, identityQuery: text.trim(),
    directoryOrganization: filters.organization ?? '', directoryCategory: filters.category ?? '', directoryGroup: filters.group ?? null,
    directoryLastContactAfter: filters.last_contact_after?.slice(0, 10) ?? '',
    directoryLastContactBefore: filters.last_contact_before?.slice(0, 10) ?? '',
  };
}
