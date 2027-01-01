import type {
  CommunicationService, PersonAttributesResponse, PersonCategory, PersonContactPoint, PersonContactPointInputRequest,
  PersonIdentifier, PersonMedia, PersonProfilePatchRequest, StructuredPersonProfile,
} from '../api/generated/models';
import { tick } from 'svelte';
import { ARCHIVED_IMAGE_TYPES } from '../components/reader/inline-images';
import { trimAttributeText } from '../directory/attribute-text';
import { DATE_LABELS } from '../directory/contact-labels';
import { postalAddressText } from '../directory/postal-address';
import { contactRoutes } from './contact-links';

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
    const bare = !/^[a-z][a-z0-9+.-]*:(?!\d+(?:[/?#]|$))/i.test(text);
    // A social handle can look exactly like a hostname, but not like an address with a path.
    if (bare && !pasted && input.address_kind !== 'url' && !text.includes('/')) continue;
    try {
      const url = new URL(bare ? 'https://' + text : text);
      if ((url.protocol === 'https:' || url.protocol === 'http:') &&
          url.hostname.includes('.') && !url.username && !url.password) return url;
    } catch {
      continue;
    }
  }
  return null;
}

function host(url: URL): string {
  return url.hostname.replace(/^www\./, '');
}

/** The point's own web address, or for a saved username the profile page its service declares. */
export function profileLink(point: PersonContactPoint, services: CommunicationService[]): URL | null {
  const own = webLink(point);
  if (own || (point.address_kind !== 'social' && point.address_kind !== 'username') || !point.service_slug) return own;
  const template = services.find(service => service.slug === point.service_slug && service.is_active)?.profile_url_template;
  const username = point.original_value.trim().replace(/^@/, '');
  // A dot segment would climb out of the template's path.
  if (!template?.includes('{username}') || !username || username.includes(':') || username === '.' || username === '..') return null;
  return webLink(template.replace('{username}', () => encodeURIComponent(username)));
}

export function linkKey(url: URL): string {
  return url.host.replace(/^www\./, '') + url.pathname.replace(/\/$/, '') + url.search + url.hash;
}

function readableLink(text: string): string {
  try {
    return decodeURI(text);
  } catch {
    return text;
  }
}

export function linkText(point: PersonContactPoint): string {
  const url = webLink(point);
  if (!url) return point.original_value;
  if (point.address_kind === 'social' && !url.search) return readableLink(url.pathname.split('/').filter(Boolean).at(-1) ?? host(url));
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
    original_value: readableLink(url.href), uri: url.href, envelope: { source: 'user' },
  };
}

export function newTags(text: string, existing: PersonCategory[]): string[] {
  const seen = new Set(existing.map(tag => tag.normalized_value));
  const tags: string[] = [];
  for (const tag of text.split(',').map(trimAttributeText)) {
    // Match Go's strings.ToLower, which maps each code point independently to one code point.
    const key = Array.from(tag, c => String.fromCodePoint(c.toLowerCase().codePointAt(0)!)).join('');
    if (!tag || seen.has(key)) continue;
    seen.add(key);
    tags.push(tag);
  }
  return tags;
}

const unusablePhoto = 'Choose a JPEG, PNG, WebP or GIF image.';

function hasTransparency(context: CanvasRenderingContext2D): boolean {
  const { width, height } = context.canvas;
  const { data } = context.getImageData(0, 0, width, height);
  for (let alpha = 3; alpha < data.length; alpha += 4) {
    if (data[alpha] < 255) return true;
  }
  return false;
}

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
  const type = hasTransparency(context) ? 'image/png' : 'image/jpeg';
  return { type, data: canvas.toDataURL(type).split(',')[1] };
}

export async function photoPatch(file: File, shown?: PersonMedia): Promise<PersonProfilePatchRequest> {
  if (!ARCHIVED_IMAGE_TYPES.has(file.type)) throw new Error(unusablePhoto);
  const { type, data } = await fitPhoto(file);
  const envelope = { source: 'user', pref: 1, ...(shown && { ordinal: shown.envelope.ordinal }) };
  return { media: {
    add: [{ media_kind: 'photo', media_type: type, data, envelope }],
    supersede: shown ? [shown.envelope.id] : [],
  } };
}

interface Details {
  name: string;
  identifiers?: PersonIdentifier[];
  role?: string | null;
  profile?: StructuredPersonProfile;
}

export function detailsText({ name, identifiers, role, profile }: Details, mode: 'basic' | 'full'): string {
  const archived = contactRoutes(undefined, identifiers);
  function values(kind: 'email' | 'phone', list: 'email' | 'call'): string[] {
    const saved = profile?.contact_points.filter(point => point.address_kind === kind);
    if (!saved?.length) return archived[list].map(route => route.label);
    // A route label includes extensions stored only in the URI. Some saved values have no route.
    return [...new Set(saved.map(point => contactRoutes([point])[list][0]?.label ?? point.original_value))];
  }
  const lines = [name, ...values('email', 'email'), ...values('phone', 'call')];
  if (mode === 'full') {
    if (role) lines.push(role);
    for (const date of profile?.dates ?? []) {
      const value = date.date_text?.trim() || date.original_value.trim();
      if (value) lines.push((date.label || DATE_LABELS[date.date_kind] || 'Date') + ': ' + value);
    }
    for (const address of profile?.addresses ?? []) {
      if (address.address_kind === 'postal') lines.push(postalAddressText(address));
    }
  }
  return lines.map(line => line.trim()).filter(Boolean).join('\n');
}

/** A removed control drops focus to the page; move it to the nearest one left. */
export async function focusAfterRemove(row: HTMLElement | undefined, selector: string, index: number, add: () => HTMLElement | null | undefined): Promise<void> {
  await tick();
  if (document.activeElement !== document.body) return;
  const left = row?.querySelectorAll<HTMLElement>(selector) ?? [];
  (left[Math.min(index, left.length - 1)] ?? add())?.focus();
}
