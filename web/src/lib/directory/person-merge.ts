import { mergePersons } from '../api/generated/api/api';
import type { APIClient } from '../api/client';
import type {
  Person as GeneratedPerson,
  PersonMergeProfile as GeneratedPersonMergeProfile,
  PersonMergeRequiredError as GeneratedPersonMergeRequiredError,
  PersonMergeResult as GeneratedPersonMergeResult,
} from '../api/generated/models';

type PersonMergeProfile = GeneratedPersonMergeProfile;

export type ValidatedPersonMergeRequired = Omit<GeneratedPersonMergeRequiredError, 'error' | 'message' | 'profiles'> & {
  error: 'person_merge_required';
  message: string;
  profiles: [PersonMergeProfile, PersonMergeProfile];
};

export type PersonMergeSuccess = {
  result: GeneratedPersonMergeResult;
  survivor: GeneratedPerson;
  responseETag: string | null;
};

export function isMatchingPersonETag(value: unknown, personID: number): value is string {
  return parsePersonETag(value)?.personID === personID;
}

export function isMatchingPersonRevisionETag(
  value: unknown,
  person: Pick<GeneratedPerson, 'id' | 'revision'>,
): value is string {
  const parsed = parsePersonETag(value);
  return parsed?.personID === person.id && parsed.revision === person.revision;
}

export function validatePersonMergeRequired(value: unknown): ValidatedPersonMergeRequired | null {
  if (
    !isRecord(value) ||
    value.error !== 'person_merge_required' ||
    typeof value.message !== 'string' ||
    !Array.isArray(value.profiles) ||
    value.profiles.length !== 2
  ) {
    return null;
  }
  const profiles = value.profiles;
  const ids = new Set<number>();
  for (const profile of profiles) {
    if (!isRecord(profile) || !isRecord(profile.person)) return null;
    const personID = profile.person.id;
    const revision = profile.person.revision;
    if (!isPositiveSafeInteger(personID) || !isPositiveSafeInteger(revision) || ids.has(personID)) return null;
    const tag = parsePersonETag(profile.etag);
    if (!tag || tag.personID !== personID || tag.revision !== revision) return null;
    ids.add(personID);
  }
  return value as ValidatedPersonMergeRequired;
}

export function isPersonMergeRevisionConflict(value: unknown): boolean {
  return isRecord(value) && value.error === 'person_merge_revision_conflict';
}

function parsePersonETag(value: unknown): { personID: number; revision: number } | null {
  if (typeof value !== 'string') return null;
  const match = /^"person-([1-9]\d*)-r([1-9]\d*)"$/.exec(value);
  if (!match) return null;
  const personID = Number(match[1]);
  const revision = Number(match[2]);
  return isPositiveSafeInteger(personID) && isPositiveSafeInteger(revision) ? { personID, revision } : null;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null;
}

function isPositiveSafeInteger(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value > 0;
}

export function personName(person: GeneratedPerson): string {
  return person.display_name?.trim() || `Person ${person.id}`;
}

export function publishHint(success: PersonMergeSuccess): string | null {
  return success.result.carddav_publish_opt_out
    ? `CardDAV sync will skip ${personName(success.survivor)} until you publish them: in their profile, More actions → Publish to address book…`
    : null;
}

export async function mergeSavedPeople(
  client: APIClient, survivor: PersonMergeProfile, absorbed: PersonMergeProfile, key: string,
  options: Pick<RequestInit, 'signal' | 'keepalive'>,
): Promise<PersonMergeSuccess | { message: string; status: number; stale: boolean }> {
  const { data, response, error } = await mergePersons(
    { id: survivor.person.id }, { absorbed_person_id: absorbed.person.id },
    { ...client, ...options, headers: { 'If-Match': `${survivor.etag}, ${absorbed.etag}`, 'Idempotency-Key': key } },
  );
  if (data) {
    const tag = response.headers.get('ETag');
    return { result: data, survivor: data.person, responseETag: isMatchingPersonETag(tag, data.person.id) ? tag : null };
  }
  const message = error?.error === 'person_carddav_published'
    ? `Unpublish these people first (in each profile, More actions → Publish to address book…), then merge. Publish ${personName(survivor.person)} afterward.`
    : error?.message ?? 'The people could not be merged.';
  return { message, status: response.status, stale: isPersonMergeRevisionConflict(error) || response.status === 404 };
}
