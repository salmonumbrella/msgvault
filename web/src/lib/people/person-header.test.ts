import { afterEach, expect, it, vi } from 'vitest';
import type { AttributeDefinition, CommunicationService } from '../api/generated/models';
import { envelope, person, postalAddress } from '../directory/entity-fixtures.test-support';
import { emptyProfile } from '../directory/profile-fixtures.test-support';
import { attributeText, detailsText, linkKey, linkPoint, linkText, localTime, newTags, photoPatch, placeOf, profileLink, webLink } from './person-header';
import { fakeImageCodec, photo, point } from './person-header-fixtures.test-support';

afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); });

it('reads current pronouns by seed ID even when the slug was taken', () => {
  const definition = { slug: 'pronouns_2', universal_id: '5260f45d-7647-4929-9f06-7ebd4d0bd654', is_active: true } as AttributeDefinition;
  const current = [{ id: 1, person_id: 7, definition_id: 2, definition_slug: definition.slug, ordinal: 0,
    active_from: '', created_at: '', source: 'user', value: { type: 'text', text: ' they/them ' } }];
  const custom = { definition: { ...definition, slug: 'pronouns', universal_id: 'custom' }, current };
  expect(attributeText({ person_id: 7, attributes: [custom] })).toBeNull();
  expect(attributeText({ person_id: 7, attributes: [custom, { definition, current }] })).toBe('they/them');
  definition.is_sensitive = true;
  expect(attributeText({ person_id: 7, attributes: [{ definition, current }] })).toBeNull();
});

it('uses the first postal address for both place and local time', () => {
  const profile = emptyProfile(person(7));
  const now = new Date('2026-10-13T00:22:00Z');
  profile.addresses.push(postalAddress('Elsewhere', { address_kind: 'birth_place', timezone: 'UTC' }));
  expect(placeOf(profile)).toBeNull();
  expect(localTime(profile, now)).toBeNull();
  const address = postalAddress('Example City, EX', { locality: 'New York', timezone: 'America/New_York' });
  profile.addresses.push(address, postalAddress());
  expect(placeOf(profile)).toBe('New York');
  expect(localTime(profile, now)).toBe(new Intl.DateTimeFormat(undefined, {
    hour: 'numeric', minute: '2-digit', timeZoneName: 'short', timeZone: 'America/New_York',
  }).format(now));
  address.locality = '';
  address.timezone = 'Not/AZone';
  expect(placeOf(profile)).toBe('Example City');
  expect(localTime(profile, now)).toBeNull();
});

it('adds HTTPS to pasted hosts and websites but leaves social handles alone', () => {
  const url = webLink(' www.Example.com/team/Avery/ ')!;
  expect(url.href).toBe('https://www.example.com/team/Avery/');
  expect(linkKey(url)).toBe(linkKey(webLink('http://example.com/team/Avery')!));
  expect(linkKey(webLink('example.com:8443/team')!)).toBe('example.com:8443/team');
  expect(linkPoint(url)).toEqual({ address_kind: 'url', original_value: url.href, uri: url.href, envelope: { source: 'user' } });
  expect(linkText(point('url', 'www.example.com/path'))).toBe('example.com');
  expect(webLink(point('social', 'avery.example'))).toBeNull();
  expect(linkText(point('social', 'avery.example'))).toBe('avery.example');
  expect(linkText(point('social', 'avery', 'https://linkedin.com/in/avery-example/'))).toBe('avery-example');
  for (const value of ['javascript:alert(1)', 'ftp://example.com', 'https://localhost', 'not a link', 'a@example.com']) {
    expect(webLink(value)).toBeNull();
  }
});

it.each(['social', 'username'])('opens a %s point saved as an address without a scheme', kind => {
  const saved = point(kind, 'linkedin.com/in/avery');
  expect(webLink(saved)?.href).toBe('https://linkedin.com/in/avery');
  expect(linkKey(webLink(saved)!)).toBe(linkKey(webLink('https://www.linkedin.com/in/avery')!));
  expect(webLink(point(kind, 'avery.example'))).toBeNull();
});

it('keeps queries and fragments in link keys', () => {
  expect(linkKey(webLink('www.example.com/team/?q=1#top')!)).toBe('example.com/team?q=1#top');
});

it('labels a social profile identified by query with its host', () => {
  expect(linkText(point('social', 'https://www.facebook.com/profile.php?id=123'))).toBe('facebook.com');
});

it('tries the saved value after an invalid URI without URL.parse', () => {
  vi.stubGlobal('URL', Object.assign(class extends URL {}, { parse: undefined }));
  expect(webLink(point('url', 'example.com', 'https://['))?.href).toBe('https://example.com/');
});

it.each([
  ['linkedin.com', 'linkedin'], ['instagram.com', 'instagram'], ['facebook.com', 'facebook'],
  ['x.com', 'x'], ['twitter.com', 'x'], ['bsky.app', 'bluesky'],
  ['github.com', undefined], ['mastodon.social', undefined],
])('saves %s as social with only seeded services', (host, slug) => {
  const url = webLink('www.' + host + '/avery')!;
  expect(linkPoint(url)).toStrictEqual({
    address_kind: 'social', ...(slug && { service_slug: slug }), original_value: url.href, uri: url.href, envelope: { source: 'user' },
  });
});

it('builds a username\'s link from its service template with the name encoded', () => {
  const service = (slug: string, profile_url_template?: string, is_active = true) => ({ slug, profile_url_template, is_active } as CommunicationService);
  const services = [service('telegram', 'https://t.me/{username}'), service('matrix'), service('old', 'https://example.com/{username}', false),
    service('script', 'javascript:alert({username})')];
  const saved = (value: string, slug?: string, kind = 'social') => ({ ...point(kind, value), service_slug: slug });
  expect(profileLink(saved('@avery', 'telegram'), services)!.href).toBe('https://t.me/avery');
  expect(profileLink(saved('avery/../x?y=1#z', 'telegram'), services)!.href).toBe('https://t.me/avery%2F..%2Fx%3Fy%3D1%23z');
  expect(profileLink(saved('$&', 'telegram'), services)!.href).toBe('https://t.me/%24%26');
  for (const plain of [saved('avery'), saved('avery', 'unknown'), saved('avery', 'matrix'), saved('avery', 'old'), saved('avery', 'script'),
    saved('..', 'telegram'), saved('@', 'telegram'), saved('ftp://example.com/avery', 'telegram'), saved('mailto:avery@example.com', 'telegram')]) {
    expect(profileLink(plain, services)).toBeNull();
  }
  expect(profileLink(saved('avery', 'telegram', 'username'), services)?.href).toBe('https://t.me/avery');
  const own = { ...saved('avery', 'telegram'), uri: 'https://example.com/avery' };
  expect(profileLink(own, services)!.href).toBe('https://example.com/avery');
});

it('drops blank and repeated tags while keeping the first spelling', () => {
  const saved = [{ person_id: 7, envelope: envelope(1), original_value: 'Mentor', normalized_value: 'mentor' }];
  expect(newTags(' MENTOR, ,Climbing,climbing, Music ', saved)).toEqual(['Climbing', 'Music']);
});

it('trims a tag as the server does', () => {
  const saved = [{ person_id: 7, envelope: envelope(1), original_value: 'Mentor', normalized_value: 'mentor' }];
  // U+0085 is white space to Go, but not to String.prototype.trim.
  expect(newTags('\u0085MENTOR, music', saved)).toEqual(['music']);
});

it('matches the server’s single-code-point lowercase for tag repeats', () => {
  const saved = [{ person_id: 7, envelope: envelope(1), original_value: 'ΟΣ', normalized_value: 'οσ' }];
  expect(newTags('ΟΣ, İ, i, fresh', saved)).toEqual(['İ', 'fresh']);
});

it('supersedes only the shown photo and keeps its ordinal, zero included', async () => {
  fakeImageCodec(3, 2);
  const shown = photo(6);
  shown.envelope.ordinal = 0;
  const file = new File([new Uint8Array([1, 2, 3])], 'avatar.png', { type: 'image/png' });
  expect(await photoPatch(file, shown)).toEqual({ media: {
    add: [{ media_kind: 'photo', media_type: 'image/png', data: btoa('3x2'), envelope: { source: 'user', pref: 1, ordinal: 0 } }],
    supersede: [6],
  } });
  expect((await photoPatch(file, undefined)).media).toMatchObject({ add: [{ envelope: { source: 'user', pref: 1 } }], supersede: [] });
});

it.each([
  ['image/jpeg', 4000, 3000, 'image/jpeg', '512x384'],
  ['image/png', 600, 2400, 'image/png', '128x512'],
  ['image/webp', 300, 200, 'image/png', '300x200'],
  ['image/gif', 5000, 1, 'image/png', '512x1'],
])('sends a %s photo of %ix%i redrawn within 512', async (type, width, height, sent, size) => {
  const { decode, drawImage } = fakeImageCodec(width, height);
  const file = new File([new Uint8Array(9 * 1024 * 1024)], 'avatar', { type });
  const added = (await photoPatch(file, undefined)).media!.add![0]!;
  expect(decode).toHaveBeenCalledWith(file);
  expect(drawImage).toHaveBeenCalledOnce();
  expect([added.media_type, atob(added.data!)]).toEqual([sent, size]);
});

it('rejects a type it does not keep and a file the browser cannot decode', async () => {
  const message = 'Choose a JPEG, PNG, WebP or GIF image.';
  const { decode } = fakeImageCodec(1, 1);
  await expect(photoPatch(new File(['x'], 'a.txt', { type: 'text/plain' }), undefined)).rejects.toThrow(message);
  expect(decode).not.toHaveBeenCalled();
  decode.mockRejectedValueOnce(new DOMException('The source image could not be decoded.', 'InvalidStateError'));
  await expect(photoPatch(new File(['x'], 'a.png', { type: 'image/png' }), undefined)).rejects.toThrow(message);
});

it('copies archived email alongside a saved phone, adding job, dates and addresses only for full details', () => {
  const profile = emptyProfile(person(7));
  profile.contact_points.push(point('phone', '+12025550123'));
  profile.dates.push({ person_id: 7, envelope: envelope(2), date_kind: 'birthday', date: { month: 5, day: 1 }, original_value: '--0501', date_text: 'May 1' });
  profile.addresses.push(postalAddress());
  const identifier = { participant_id: 1, is_primary: true, provenance: 'observed' };
  const identifiers = [{ ...identifier, type: 'email', value: 'avery@example.com' }, { ...identifier, type: 'phone', value: '+12025550124' }];
  const details = { name: 'Avery', identifiers, role: 'Engineer at Example', profile };
  const basic = 'Avery\navery@example.com\n+12025550123';
  expect(detailsText(details, 'basic')).toBe(basic);
  expect(detailsText(details, 'full')).toBe(basic + '\nEngineer at Example\nBirthday: May 1\n12 Maple Ave');
  expect(detailsText({ name: 'Avery', role: ' ' }, 'full')).toBe('Avery');
});

it('copies a repeated saved email or phone once', () => {
  const profile = emptyProfile(person(7));
  profile.contact_points.push(point('email', 'avery@example.com'), point('email', 'avery@example.com', undefined, 2),
    point('phone', '+12025550123', undefined, 3), point('phone', '+12025550123', undefined, 4));
  expect(detailsText({ name: 'Avery', profile }, 'basic')).toBe('Avery\navery@example.com\n+12025550123');
});

it('leaves birth and death places out of full details', () => {
  const profile = emptyProfile(person(7));
  profile.addresses.push(postalAddress('Example Harbour', { address_kind: 'birth_place' }),
    postalAddress('Example Ridge', { address_kind: 'death_place' }), postalAddress());
  expect(detailsText({ name: 'Avery', profile }, 'full')).toBe('Avery\n12 Maple Ave');
});

it('copies saved text even without a route and preserves extensions stored only in a URI', () => {
  const profile = emptyProfile(person(7));
  profile.contact_points.push(point('email', 'avery [at] example.com'), point('phone', '+12025550123 ext. 45'),
    point('phone', '+12025550124', 'tel:+12025550124;ext=42'));
  const identifiers = [{ participant_id: 1, type: 'email', value: 'old@example.com', is_primary: true, provenance: 'observed' }];
  const details = { name: 'Avery', profile, identifiers };
  expect(detailsText(details, 'basic')).toBe('Avery\navery [at] example.com\n+12025550123 ext. 45\n+12025550124 ext. 42');
});
