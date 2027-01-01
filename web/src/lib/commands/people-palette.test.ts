import { describe, expect, it } from 'vitest';
import { createAPIClient } from '../api/client';
import { directoryPerson } from '../directory/entity-data.test-support';
import { canCreatePerson, findPalettePeople, personRow, RecentPeople } from './people-palette';

describe('findPalettePeople', () => {
  it('keeps directory order and looks up contact labels only for unnamed people', async () => {
    const paths: string[] = [];
    const chat = { kind: 'matrix', value: '@ada:example.com' };
    const phone = { kind: 'phone', value: '+12025550123' };
    const email = { kind: 'email', value: 'ada@example.com' };
    const client = createAPIClient(async input => {
      const url = new URL((input as Request).url);
      paths.push(url.pathname);
      if (url.pathname === '/api/v1/people/directory') {
        expect(url.searchParams.get('q')).toBe('ada');
        expect(url.searchParams.get('limit')).toBe('20');
        return Response.json({ people: [
          directoryPerson(7, { display_name: 'Ada Rivers' }),
          ...[5, 3, 8, 9].map(id => directoryPerson(id, { display_name: '' })),
        ] });
      }
      if (url.pathname === '/api/v1/people/5/identities') return Response.json({ identities: [phone, email] });
      if (url.pathname === '/api/v1/people/3/identities') return Response.json({ identities: [phone] });
      if (url.pathname === '/api/v1/people/8/identities') return Response.json({ identities: [chat] });
      return Response.json({}, { status: 500 });
    });

    const people = await findPalettePeople(client, 'ada', new AbortController().signal);
    expect(people.map(person => person.label)).toEqual(['Ada Rivers', email.value, phone.value, 'Person 8', 'Person 9']);
    expect(people.map(person => person.name)).toEqual(['Ada Rivers', undefined, undefined, undefined, undefined]);
    expect(paths).toHaveLength(5);
    expect(paths).not.toContain('/api/v1/people/7/identities');
    expect(canCreatePerson('Person 8', people)).toBe(true);
  });

  it.each([
    ['sam', 'q', 'sam'],
    [' Sam.Q@Example.com ', 'address', 'Sam.Q@Example.com'],
    ['+1 (202) 555-0123', 'address', '+12025550123'],
    ['555.0123', 'address', '5550123'],
    ['00 1 202 555 0123', 'address', '+12025550123'],
    ['555 012', 'q', '555 012'],
    ['Room 5550123', 'q', 'Room 5550123'],
  ])('searches %j by %s', async (text, param, value) => {
    let sent: URLSearchParams | undefined;
    const client = createAPIClient(async input => {
      sent = new URL((input as Request).url).searchParams;
      return Response.json({ people: [] });
    });
    await findPalettePeople(client, text, new AbortController().signal);
    expect(Object.fromEntries(sent!)).toEqual({ [param]: value, limit: '20' });
  });

  it('propagates directory failures', async () => {
    const client = createAPIClient(async () => Response.json({ message: 'Unavailable' }, { status: 503 }));
    await expect(findPalettePeople(client, 'ada', new AbortController().signal)).rejects.toThrow('Unavailable');
  });

  it('shows only available details under the avatar and label', async () => {
    const last_contact_at = new Date(Date.now() - 3 * 86400000).toISOString();
    const organizations = ['Example Labs'];
    const client = createAPIClient(async () => Response.json({ people: [
      directoryPerson(7, { display_name: 'Ada', organizations, last_contact_at }),
      directoryPerson(8, { organizations }),
      directoryPerson(9, { last_contact_at }),
      directoryPerson(10),
    ] }));
    const people = await findPalettePeople(client, 'ada', new AbortController().signal);
    const rows = people.map(person => personRow(person, 'People'));
    expect(rows[0]).toMatchObject({ id: 'person:7', label: 'Ada', section: 'People', avatar: { name: 'Ada' } });
    expect(rows.map(row => row.description)).toEqual([
      'Example Labs · Last contact 3d', 'Example Labs', 'Last contact 3d', undefined,
    ]);
  });
});

it('offers creation only for a new name, preserving accents', async () => {
  // The directory matches in NFC but returns the name as stored, here decomposed.
  const client = createAPIClient(async () => Response.json({ people: [
    directoryPerson(7, { display_name: 'Zoe\u0308' }),
    directoryPerson(8, { display_name: 'Ada  Rivers' }),
  ] }));
  const people = await findPalettePeople(client, 'Zo\u00eb', new AbortController().signal);
  for (const text of [' ZO\u00cb ', 'ada rivers ', 'ada   rivers', 'zoe@example.com', 'from:zoe', '123 !']) {
    expect(canCreatePerson(text, people)).toBe(false);
  }
  expect(canCreatePerson('Zoe', people)).toBe(true);
  expect(canCreatePerson('林', people)).toBe(true);
});

describe('RecentPeople', () => {
  const key = 'msgvault.palette.recent-people';

  it('persists ten distinct people, moves a renamed person first and forgets a missing one', () => {
    const recent = new RecentPeople();
    for (let id = 1; id <= 11; id++) recent.remember({ id, label: `Person ${id}` });
    const renamed = { id: 4, label: 'Ada', description: 'Example Labs' };
    recent.remember(renamed);
    const restored = new RecentPeople();
    expect(restored.people.map(person => person.id)).toEqual([4, 11, 10, 9, 8, 7, 6, 5, 3, 2]);
    expect(JSON.parse(localStorage.getItem(key)!)[0]).toEqual({ id: 4, label: 'Ada' });
    restored.relabel(10, 'Bea');
    restored.relabel(99, 'Never opened');
    expect(restored.people.map(person => person.id)).toEqual([4, 11, 10, 9, 8, 7, 6, 5, 3, 2]);
    expect(restored.people[2]).toEqual({ id: 10, label: 'Bea' });
    restored.forget(4);
    expect(new RecentPeople().people).toEqual(restored.people);
    expect(restored.people).toHaveLength(9);
  });

  it('ignores unreadable storage and keeps valid entries in a mixed list', () => {
    localStorage.setItem(key, '{');
    expect(new RecentPeople().people).toEqual([]);
    const ada = { id: 7, label: 'Ada' };
    localStorage.setItem(key, JSON.stringify([null, { id: '7', label: 'Bad' }, ada, { id: 8, label: ' ' }, ada]));
    expect(new RecentPeople().people).toEqual([ada]);
  });
});
