import type { PersonDate, PersonName } from '../api/generated/models';

export const CONTACT_LABELS: Record<string, string> = {
  email: 'Email',
  phone: 'Phone',
  username: 'Username',
  impp: 'Messaging',
  url: 'Website',
  social: 'Social',
  calendar: 'Calendar',
  contact_uri: 'Contact link',
  org_directory: 'Directory page',
  language: 'Language',
};

const DATE_LABELS: Record<string, string> = { birthday: 'Birthday', anniversary: 'Anniversary', death: 'Died' };

export function nameText(name: PersonName): string {
  return name.formatted ?? ([name.given_name, name.family_name].filter(Boolean).join(' ') || name.original_value);
}

export function dateLabel(date: PersonDate): string {
  return date.label ?? DATE_LABELS[date.date_kind] ?? 'Date';
}

export function dateText(date: PersonDate): string {
  return date.date_text ?? date.original_value;
}
