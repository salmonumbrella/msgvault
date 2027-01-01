import type {
  CommunicationService, PersonAttributesResponse, PersonCategory, PersonContactPoint, PersonContactPointInputRequest,
  PersonIdentifier, PersonProfilePatchRequest, StructuredPersonProfile,
} from '../api/generated/models';
import { ARCHIVED_IMAGE_TYPES } from '../components/reader/inline-images';
import { trimAttributeText } from '../directory/attribute-text';
import { DATE_LABELS } from '../directory/contact-labels';
import { postalAddressText } from '../directory/postal-address';
import { contactRoutes, type ContactRoutes } from './contact-links';

// AttributeUniversalIDPronouns in store/attribute_seed.go. Custom fields can take the slug.
const pronounsID = '5260f45d-7647-4929-9f06-7ebd4d0bd654';

export function attributeText(attributes: PersonAttributesResponse | undefined): string | null {
  const group = attributes?.attributes?.find(({ definition }) => definition.universal_id === pronounsID);
  if (!group?.definition.is_active || group.definition.is_sensitive) return null;
  return trimAttributeText(group.current[0]?.value.text ?? '') || null;
}

function postal(profile: StructuredPersonProfile | undefined) {
  return profile?.addresses.find(address => address.address_kind === 'postal');
}

export function placeOf(profile: StructuredPersonProfile | undefined): string | null {
  const address = postal(profile);
  if (!address) return null;
  return address.locality?.trim() || postalAddressText(address).split(',')[0].trim() || null;
}

export function localTime(profile: StructuredPersonProfile | undefined, now: Date): string | null {
  const timeZone = postal(profile)?.timezone;
  if (!timeZone) return null;
  try {
    return new Intl.DateTimeFormat(undefined, { hour: 'numeric', minute: '2-digit', timeZoneName: 'short', timeZone }).format(now);
  } catch {
    return null;
  }
}

export function webLink(input: string | PersonContactPoint): URL | null {
  const pasted = typeof input === 'string';
  const candidates = pasted ? [input] : [input.uri, input.original_value];
  for (const candidate of candidates) {
    const text = candidate?.trim();
    if (!text) continue;
    // A social handle can look exactly like a hostname.
    const bare = !/^[a-z][a-z0-9+.-]*:(?!\d+(?:[/?#]|$))/i.test(text);
    if (bare && !pasted && input.address_kind !== 'url') continue;
    const url = URL.parse(bare ? 'https://' + text : text);
    if (url && (url.protocol === 'https:' || url.protocol === 'http:') &&
        url.hostname.includes('.') && !url.username && !url.password) return url;
  }
  return null;
}

function host(url: URL): string {
  return url.hostname.replace(/^www\./, '');
}

/** The point's own web address, or for a saved username the profile page its service declares. */
export function profileLink(point: PersonContactPoint, services: CommunicationService[]): URL | null {
  const own = webLink(point);
  if (own || point.address_kind !== 'social' || !point.service_slug) return own;
  const template = services.find(service => service.slug === point.service_slug && service.is_active)?.profile_url_template;
  const username = point.original_value.trim().replace(/^@/, '');
  // A dot segment would climb out of the template's path.
  if (!template?.includes('{username}') || !username || username === '.' || username === '..') return null;
  return webLink(template.replace('{username}', () => encodeURIComponent(username)));
}

export function linkKey(url: URL): string {
  return url.host.replace(/^www\./, '') + url.pathname.replace(/\/$/, '');
}

export function linkText(point: PersonContactPoint): string {
  const url = webLink(point);
  if (!url) return point.original_value;
  if (point.address_kind === 'social') return url.pathname.split('/').filter(Boolean).at(-1) ?? host(url);
  return host(url);
}

// GitHub and Mastodon have no seeded service slug.
const socialServices = new Map([
  ['linkedin.com', 'linkedin'], ['instagram.com', 'instagram'], ['facebook.com', 'facebook'],
  ['x.com', 'x'], ['twitter.com', 'x'], ['bsky.app', 'bluesky'], ['github.com', ''], ['mastodon.social', ''],
]);

export function linkPoint(url: URL): PersonContactPointInputRequest {
  const slug = socialServices.get(host(url));
  return {
    address_kind: slug === undefined ? 'url' : 'social',
    ...(slug && { service_slug: slug }),
    original_value: url.href, uri: url.href, envelope: { source: 'user' },
  };
}

export function newTags(text: string, existing: PersonCategory[]): string[] {
  const seen = new Set(existing.map(tag => tag.normalized_value));
  const tags: string[] = [];
  for (const tag of text.split(',').map(value => value.trim())) {
    const key = tag.toLowerCase();
    if (!tag || seen.has(key)) continue;
    seen.add(key);
    tags.push(tag);
  }
  return tags;
}

const unusablePhoto = 'Choose a JPEG, PNG, WebP or GIF image.';

/** Redraws a photo at most 512 on a side, which leaves its location and other metadata behind. */
async function fitPhoto(file: File): Promise<{ type: string; data: string }> {
  // The browser applies the photo's rotation as it decodes.
  const bitmap = await createImageBitmap(file).catch(() => { throw new Error(unusablePhoto); });
  const scale = Math.min(1, 512 / Math.max(bitmap.width, bitmap.height));
  const canvas = document.createElement('canvas');
  canvas.width = Math.max(1, Math.round(bitmap.width * scale));
  canvas.height = Math.max(1, Math.round(bitmap.height * scale));
  const context = canvas.getContext('2d');
  if (context) {
    context.imageSmoothingQuality = 'high';
    context.drawImage(bitmap, 0, 0, canvas.width, canvas.height);
  }
  bitmap.close();
  if (!context) throw new Error(unusablePhoto);
  const type = file.type === 'image/jpeg' ? 'image/jpeg' : 'image/png';
  return { type, data: canvas.toDataURL(type).split(',')[1] };
}

export async function photoPatch(file: File, profile: StructuredPersonProfile | undefined): Promise<PersonProfilePatchRequest> {
  if (!ARCHIVED_IMAGE_TYPES.has(file.type)) throw new Error(unusablePhoto);
  const { type, data } = await fitPhoto(file);
  // The server returns current media in preference order, then ordinal.
  const photos = profile?.media.filter(item => item.media_kind === 'photo' && item.has_data) ?? [];
  const supersede = photos.filter((item, i) => i === 0 || item.envelope.pref === 1).map(item => item.envelope.id);
  return { media: {
    add: [{ media_kind: 'photo', media_type: type, data, envelope: { source: 'user', pref: 1 } }],
    supersede,
  } };
}

interface Details {
  name: string;
  routes: ContactRoutes;
  identifiers?: PersonIdentifier[];
  role?: string | null;
  profile?: StructuredPersonProfile;
}

export function detailsText({ name, routes, identifiers, role, profile }: Details, mode: 'basic' | 'full'): string {
  const archived = contactRoutes(undefined, identifiers);
  const emails = routes.email.length ? routes.email : archived.email;
  const phones = routes.call.length ? routes.call : archived.call;
  const lines = [name, ...emails.map(route => route.label), ...phones.map(route => route.label)];
  if (mode === 'full') {
    if (role) lines.push(role);
    for (const date of profile?.dates ?? []) {
      const value = date.date_text?.trim() || date.original_value.trim();
      if (value) lines.push((date.label || DATE_LABELS[date.date_kind] || 'Date') + ': ' + value);
    }
    for (const address of profile?.addresses ?? []) lines.push(postalAddressText(address));
  }
  return lines.map(line => line.trim()).filter(Boolean).join('\n');
}
