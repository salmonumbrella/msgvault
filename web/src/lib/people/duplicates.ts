import type { IdentityMatchCandidate, PersonContactPoint, PersonIdentifier, PersonIdentity, StructuredPersonProfile } from '../api/generated/models';
import { nameText, dateLabel, dateText } from '../directory/contact-labels';
import { personName } from '../directory/person-merge';
import { postalAddressText } from '../directory/postal-address';
import { identityBasisLabel } from '../relationships/identity-chip';
import { formatRelativeTime } from '../util/format';
import { addressKey, contactRoutes } from './contact-links';

/** A match joins two endpoints of different kinds, so ids are only unique with their kind: "participant:12". */
export function endpointKey(candidate: IdentityMatchCandidate, side: 'left' | 'right'): string {
  return side === 'left' ? `${candidate.left_kind}:${candidate.left_id}` : `${candidate.right_kind}:${candidate.right_id}`;
}

// Endpoints with nothing to look up are named for what they are, with the value they matched on.
export const ENDPOINT_NAMES: Readonly<Record<string, string>> = {
  carddav_resource: 'Address-book contact',
  contact_point: 'Contact detail',
  observation: 'Seen in messages',
};

export interface EndpointSummary {
  id: number;
  name: string;
  address: string;
  lastAt: string | null;
  count?: number;
  identifiers?: PersonIdentifier[];
}

export type SavedSide = StructuredPersonProfile & { etag: string; identities: PersonIdentity[] };
export type ComparisonSide = SavedSide | EndpointSummary | 'failed' | undefined;

export function savedID(row: IdentityMatchCandidate, side: 'left' | 'right'): number | undefined {
  return row[`${side}_kind`] === 'person' ? row[`${side}_id`] : row[`${side}_person`]?.person_id;
}

export const TIER_LABEL = { very_likely: 'Very likely', likely: 'Likely', check_carefully: 'Check carefully' } as const;
type Tier = keyof typeof TIER_LABEL;

export function tierOf(row: IdentityMatchCandidate): Tier {
  return row.review?.tier ?? 'check_carefully';
}

export function reasonLabel(row: IdentityMatchCandidate): string {
  return row.review?.reason ?? identityBasisLabel(row.basis).replace(/^./, letter => letter.toUpperCase());
}

export function decidedLabel(row: IdentityMatchCandidate): string {
  const label = row.application_pending ? 'Merge pending' : row.state === 'rejected' ? 'Kept separate' : 'Merged';
  return `${label} · ${formatRelativeTime(row.decided_at ?? row.updated_at)}`;
}

export function groupByTier(rows: IdentityMatchCandidate[]) {
  return (Object.keys(TIER_LABEL) as Tier[])
    .map(tier => ({ tier, rows: rows.filter(row => tierOf(row) === tier) }))
    .filter(group => group.rows.length > 0);
}

export function summaryName(summary: EndpointSummary | 'failed' | undefined): string {
  return summary === 'failed' ? 'Person details unavailable' : summary?.name ?? 'Loading person';
}

const labels = { name: 'Name', email: 'Email', phone: 'Phone', other: 'Other contact', address: 'Address', dates: 'Dates', categories: 'Categories' };
type Field = keyof typeof labels;
const fields = Object.keys(labels) as Field[];

function contactValue(kind: string, value: string, point?: PersonContactPoint) {
  const key = addressKey(kind, point?.normalized_value || value);
  const route = kind === 'phone' && point ? contactRoutes([point]).call[0] : undefined;
  const extension = route?.href.match(/;ext=\d+$/i);
  if (route && extension) return { label: route.label, key: key + extension[0] };
  if (kind === 'email' || kind === 'phone') return { label: value, key };
  const scope = [point?.service_slug, point?.scope_kind, point?.scope_value].filter(Boolean).join(' · ');
  const suffix = scope ? ` · ${scope}` : '';
  return { label: `${kind}: ${value}${suffix}`, key: key + suffix };
}

function values(side: ComparisonSide) {
  const result = new Map<Field, Map<string, string>>();
  function add(field: Field, value: string, key = value) {
    if (!value.trim()) return;
    if (!result.has(field)) result.set(field, new Map());
    result.get(field)!.set(key.trim(), value.trim());
  }
  function contact(kind: string, value: string, point?: PersonContactPoint) {
    const field = kind === 'email' || kind === 'phone' ? kind : 'other';
    const { label, key } = contactValue(kind, value, point);
    add(field, label, key);
  }
  if (side && side !== 'failed') {
    if ('person' in side) {
      add('name', side.person.display_name ?? '');
      for (const name of side.names ?? []) add('name', nameText(name));
      for (const link of side.identities) contact(link.kind, link.value);
      for (const point of side.contact_points ?? []) contact(point.address_kind, point.original_value, point);
      for (const address of side.addresses ?? []) add('address', postalAddressText(address));
      for (const date of side.dates ?? []) add('dates', `${dateLabel(date)}: ${dateText(date)}`);
      for (const category of side.categories ?? []) add('categories', category.original_value, category.normalized_value);
    } else {
      add('name', side.name);
      for (const id of side.identifiers ?? []) contact(id.type, id.value);
      if (!side.identifiers?.length) add('other', side.address);
    }
  }
  return result;
}

export function comparisonRows(left: ComparisonSide, right: ComparisonSide) {
  const a = values(left), b = values(right);
  return fields.filter(key => a.has(key) || b.has(key)).map(key => {
    const l = a.get(key) ?? new Map<string, string>(), r = b.get(key) ?? new Map<string, string>();
    const same = l.size === r.size && [...l.keys()].every(value => r.has(value));
    return { key, label: labels[key], left: [...l.values()], right: [...r.values()], same };
  }).sort((a, b) => Number(a.same) - Number(b.same));
}

export function suggestKeeper(left: SavedSide, right: SavedSide): number {
  const hasName = (side: SavedSide) => {
    const name = side.person.display_name?.trim();
    return name && !/^(?:\p{L}[.\s]+)*\p{L}\.?$|^\p{Lu}{2,3}$/u.test(name) ? 1 : 0;
  };
  const score = (side: SavedSide) => 2 * hasName(side) + 3 * (side.contact_points?.length ?? 0)
    + 2 * (side.addresses?.length ?? 0) + (side.dates?.length ?? 0) + (side.categories?.length ?? 0)
    + 2 * (side.person.participant_ids?.length ?? 0);
  const diff = score(left) - score(right);
  return diff === 0 ? Math.min(left.person.id, right.person.id) : diff > 0 ? left.person.id : right.person.id;
}

export function mergeOutcomeLines(keep: SavedSide, other: SavedSide): string[] {
  const existing = values(keep), additions: string[] = [];
  const count = (n: number, label: string, plural = label + 's') => {
    if (n) additions.push(`${n} ${n === 1 ? label : plural}`);
  };
  for (const [field, row] of values(other)) {
    const n = [...row.keys()].filter(key => !existing.get(field)?.has(key)).length;
    if (field === 'categories') count(n, 'category', 'categories');
    else if (field === 'address') count(n, 'address', 'addresses');
    else if (field === 'dates') count(n, 'date');
    else if (field !== 'name') count(n, labels[field].toLowerCase());
  }
  count(other.person.participant_ids?.length ?? 0, 'linked contact');
  const name = personName(keep.person);
  return [
    `${name}'s name stays. The other person's saved names and photos carry over.`,
    ...(additions.length ? [`Adds ${new Intl.ListFormat('en').format(additions)}.`] : []),
    `Where only one value fits, such as Pronouns, ${name}'s stays and the other is listed in History.`,
    `If both have the same current job or connection, ${name}'s notes and dates on it stay and the other's are not kept.`,
    "The other person's pins are not kept, so automatic updates may change those fields.",
    `If either person is tracked or enrolled in briefs, ${name} will be too.`,
    `Approvals to send to the other person end, and so does ${name}'s all-routes approval. Draft-only limits stay.`,
  ];
}
