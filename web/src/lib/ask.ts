export const ASK_MIN_LENGTH = 3;

export function canAsk(text: string): boolean {
  return [...text.trim()].length >= ASK_MIN_LENGTH;
}

export const generalLabels = new Map([
  ['not_contacted_3_months', 'Not contacted in over 3 months'],
  ['overdue', 'Overdue to contact'],
  ['keeping_in_touch', 'Keeping in touch'],
  ['not_keeping_in_touch', 'Not keeping in touch'],
  ['missing_email', 'No email address'],
  ['missing_phone', 'No phone number'],
  ['missing_place', 'No location'],
]);
