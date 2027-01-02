import type {
  PartialDate, PersonAddress, PersonContactPoint, PersonProfilePatchRequest, ValueEnvelope, ValueEnvelopeInput,
} from '../api/generated/models';

type Section = 'contact_points' | 'addresses';
type Field = PersonContactPoint | PersonAddress;

// A replacement is a user value. Only the old source owns its references and confidence.
export function keptEnvelope(current: { envelope: ValueEnvelope }): ValueEnvelopeInput {
  const { ordinal, pref, type_label, type_tokens, vcard, active_from } = current.envelope;
  return { source: 'user', ordinal, pref, type_label, type_tokens, active_from, vcard: Object.keys(vcard).length ? vcard : undefined };
}

function isLabel(token: string): boolean {
  return !['internet', 'voice', 'pref', 'fax', 'pager', 'video', 'text', 'textphone'].includes(token.toLowerCase());
}

export function typeLabel(envelope: ValueEnvelope): string | null {
  if (envelope.type_label) return envelope.type_label;
  const token = envelope.type_tokens?.find(isLabel)?.toLowerCase();
  return token === 'cell' ? 'mobile' : token ?? null;
}

function replacement(section: Section, record: Field, envelope: ValueEnvelopeInput) {
  const { address_kind, original_value } = record;
  if (section === 'contact_points') {
    const { uri, service_slug, scope_kind, scope_value } = record as PersonContactPoint;
    return { address_kind, original_value, uri, service_slug, scope_kind, scope_value, envelope };
  }
  const {
    post_office_box, extended_address, street_address, locality, region, postal_code, country_name,
    extended_components, free_text, label, geo_uri, place_uri, country_code, timezone,
  } = record as PersonAddress;
  return {
    address_kind, original_value, post_office_box, extended_address, street_address, locality, region,
    postal_code, country_name, extended_components, free_text, label, geo_uri, place_uri, country_code, timezone, envelope,
  };
}

export function labelPatch(section: Section, record: Field, label: string): PersonProfilePatchRequest {
  const envelope = keptEnvelope(record);
  const tokens = envelope.type_tokens ?? [];
  // A custom label hides every token, so the choice replaces none of them and goes first to show.
  const index = envelope.type_label ? -1 : tokens.findIndex(isLabel);
  const token = label.toLowerCase() === 'mobile' ? 'cell' : label.toLowerCase();
  envelope.type_label = undefined;
  envelope.type_tokens = tokens.filter((value, i) => i !== index && value.toLowerCase() !== token);
  envelope.type_tokens.splice(Math.max(index, 0), 0, token);
  return { [section]: { add: [replacement(section, record, envelope)], supersede: [record.envelope.id] } };
}

export function primaryPatch(section: Section, record: Field, rows: Field[]): PersonProfilePatchRequest {
  const others = rows.filter(row => row.envelope.id !== record.envelope.id && row.envelope.pref === 1);
  const changed = [record, ...others];
  const add = changed.map(row => replacement(section, row, { ...keptEnvelope(row), pref: row === record ? 1 : undefined }));
  return { [section]: { add, supersede: changed.map(row => row.envelope.id) } };
}

export function daysUntilNext({ month, day }: PartialDate, now: Date): number | null {
  if (!month || !day) return null;
  // Count local calendar days without crossing a daylight saving boundary in elapsed hours.
  const year = now.getFullYear();
  const today = Date.UTC(year, now.getMonth(), now.getDate());
  const occurrence = (y: number) => Math.min(Date.UTC(y, month - 1, day), Date.UTC(y, month, 0));
  const next = occurrence(year);
  return ((next < today ? occurrence(year + 1) : next) - today) / 86_400_000;
}
