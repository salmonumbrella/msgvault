import { describe, expect, it } from 'vitest';
import { createAPIClient } from '../api/client';
import { directoryPerson } from '../directory/entity-data.test-support';
import { canCreatePerson, findPalettePeople, personRow, RecentPeople } from './people-palette';

describe('findPalettePeople', () => {
  it('keeps directory order and looks up contact labels only for unnamed people', async () => {
    const paths: string[] = [];
    const phone = { address_kind: 'phone', original_value: '+1 202 555 0123' };
    const email = { address_kind: 'email', original_value: 'ada@example.com' };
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
      if (url.pathname === '/api/v1/people/5/profile') return Response.json({ contact_points: [phone, email] });
      if (url.pathname === '/api/v1/people/3/profile') return Response.json({ contact_points: [phone] });
      if (url.pathname === '/api/v1/people/8/profile') return Response.json({ contact_points: [] });
      return Response.json({}, { status: 500 });
    });

    const people = await findPalettePeople(client, 'ada', new AbortController().signal);
    expect(people.map(person => person.label)).toEqual(['Ada Rivers', email.original_value, phone.original_value, 'Person 8', 'Person 9']);
    expect(people.map(person => person.name)).toEqual(['Ada Rivers', undefined, undefined, undefined, undefined]);
    expect(paths).toHaveLength(5);
    expect(paths).not.toContain('/api/v1/people/7/profile');
    expect(canCreatePerson('Person 8', people)).toBe(true);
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

it('offers creation only for a new name, preserving accents', () => {
  const people = [{ id: 7, label: 'Zoë', name: 'Zoë' }];
  for (const text of [' ZOË ', 'zoe@example.com', 'from:zoe', '123 !']) {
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
    restored.forget(4);
    expect(new RecentPeople().people).toEqual(recent.people.slice(1));
  });

  it('ignores unreadable storage and keeps valid entries in a mixed list', () => {
    localStorage.setItem(key, '{');
    expect(new RecentPeople().people).toEqual([]);
    const ada = { id: 7, label: 'Ada' };
    localStorage.setItem(key, JSON.stringify([null, { id: '7', label: 'Bad' }, ada, { id: 8, label: ' ' }, ada]));
    expect(new RecentPeople().people).toEqual([ada]);
  });
});
