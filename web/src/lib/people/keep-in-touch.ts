import { localDateStr, type AvatarRing } from '@kenn-io/kit-ui';
import type { ContactState, PersonAttributeGroup, PersonAttributesResponse, StructuredPersonProfile } from '../api/generated/models';
import { DATE_LABELS } from '../directory/contact-labels';
import { readablePartialDate } from '../directory/dates';
import { cadenceLabel } from '../directory/labels';

// contactcadence.Presets is sent with Directory pages only.
export const CONTACT_LISTS = [
  { list: 'A', days: 21, label: 'Every 3 weeks' },
  { list: 'B', days: 60, label: 'Every 2 months' },
  { list: 'C', days: 180, label: 'Every 6 months' },
  { list: 'D', days: 365, label: 'Every year' },
] as const;

// AttributeUniversalIDContactFrequency in personfacts/catalog.go. The slug can change.
const frequencyID = '34b52841-dcf5-40c6-a24e-628b049e85b2';

export function contactFrequency(attributes: PersonAttributesResponse | undefined): PersonAttributeGroup | null {
  const group = attributes?.attributes?.find(({ definition }) => definition.universal_id === frequencyID);
  return group?.definition.is_active && !group.definition.is_sensitive ? group : null;
}

export function deathText(profile: StructuredPersonProfile | undefined): string | null {
  const death = profile?.dates?.find(({ date_kind, envelope }) =>
    date_kind === 'death' && envelope.source === 'user' && !envelope.active_until && !envelope.superseded_at);
  if (!death) return null;
  // Details saves the typed text beside the parts it read, so the text shows only when it read none.
  const { year, month, day } = death.date ?? {};
  const when = year || month || day ? readablePartialDate(death.date) : death.date_text;
  return when ? `${DATE_LABELS.death} ${when}` : DATE_LABELS.death;
}

interface KeepInTouch {
  label: string;
  banner?: { text: string; tone: 'error' | 'warning' | 'info' };
  ring?: AvatarRing;
}

export function keepInTouch(state: ContactState | undefined, days: number | null | undefined, now: Date): KeepInTouch {
  if (!days) return { label: 'Keep in touch' };
  const frequency = { frequency_days: days, list: CONTACT_LISTS.find(item => item.days === days)?.list };
  if (state?.stale || !state?.cadence_due_at) {
    return { label: cadenceLabel({ ...frequency, stale: !!state?.stale, status: 'unknown' }) };
  }

  const due = new Date(state.cadence_due_at);
  const day = localDateStr(due);
  // Parse both local calendar dates at UTC midnight so clock changes don't shorten or lengthen a day.
  const remaining = (Date.parse(day) - Date.parse(localDateStr(now))) / 86_400_000;
  const label = cadenceLabel({
    ...frequency, stale: false, due_at: day, status: remaining < 0 ? 'overdue' : 'ok', days_overdue: Math.max(0, -remaining),
  });
  const result: KeepInTouch = { label };
  if (remaining < 0) {
    result.banner = { text: `Reach out: ${-remaining} ${remaining === -1 ? 'day' : 'days'} overdue`, tone: 'error' };
  } else if (remaining === 0) {
    result.banner = { text: 'Reach out today', tone: 'warning' };
  } else if (remaining <= 7) {
    // A week away is today's weekday, so "by Friday" on a Friday would read as today.
    result.banner = { text: `Reach out by ${remaining === 7 ? 'next ' : ''}${due.toLocaleDateString('en-US', { weekday: 'long' })}`, tone: 'info' };
  }
  const last = Date.parse(state.last_contact_at ?? '');
  if (last < due.getTime()) {
    const value = (now.getTime() - last) / (due.getTime() - last);
    result.ring = { label, value, tone: remaining < 0 ? 'danger' : value < 0.75 ? 'success' : 'warning' };
  }
  return result;
}
