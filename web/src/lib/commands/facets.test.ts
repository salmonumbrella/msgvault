import { describe, expect, it } from 'vitest';
import { createAPIClient } from '../api/client';
import { directoryFilters, facetValues, peopleListState, takeFacets, typedFacet } from './facets';

const group = (id: number, name: string) =>
  ({ facet: { field: 'group' as const, value: String(id), label: `group:${name}` }, label: name });
const groups = [group(4, 'Angel investors')];
const today = '2026-12-03';
const signal = new AbortController().signal;

describe('palette facets', () => {
  it('extracts complete filters and preserves ordinary text and unfinished values', () => {
    expect(takeFacets('ada Company:“Example Labs” colour:red group:"angel investors" tag:inv', groups)).toEqual({
      facets: [
        { field: 'company', value: 'Example Labs', label: 'company:Example Labs' },
        { field: 'group', value: '4', label: 'group:Angel investors' },
      ],
      rest: 'ada colour:red tag:inv',
    });
  });

  it.each([
    ['tag:', 'tag', '', false],
    ['tag: ', 'tag', '', false],
    ['company:Ex', 'company', 'Ex', false],
    ['tag:"board mem', 'tag', 'board mem', false],
    ['tag:"board group:Board ', 'tag', 'board group:Board ', false],
    ['group:"Angel investors"', 'group', 'Angel investors', false],
    ['touch:soon ', 'touch', 'soon', true],
    ['touch: soon ', 'touch', 'soon', true],
    ['group:unknown ', 'group', 'unknown', true],
    ['Contacted:recent ', 'contacted', 'recent', true],
    ['contacted:>9999y ', 'contacted', '>9999y', true],
    ['touch:due" ', 'touch', 'due"', true],
    ['group:"Board"x ', 'group', '"Board"x', true],
  ])('keeps %j available for suggestions', (token, field, partial, finished) => {
    const text = 'ada ' + token;
    expect(takeFacets(text, groups)).toEqual({ facets: [], rest: text });
    expect(typedFacet(text)).toEqual({ field, partial, finished, rest: 'ada ' });
  });

  it.each([
    ['tag: investor ', ['tag:investor'], ''],
    ['company:  "Example Labs" ada', ['company:Example Labs'], 'ada'],
    ['tag: group:"Angel investors" ', ['group:Angel investors'], 'tag: '],
  ])('reads %j with its space as part of the filter', (text, labels, rest) => {
    const taken = takeFacets(text, groups);
    expect(taken.facets.map(facet => facet.label)).toEqual(labels);
    expect(taken.rest).toBe(rest);
  });

  it.each([
    ['equipe', ['Équipe'], 'Équipe'],
    ['équipe', ['Equipe', 'Équipe'], 'Équipe'],
    ['èquipe', ['Equipe', 'Équipe'], undefined],
  ])('matches group:%s among %j', (typed, names, label) => {
    const { facets } = takeFacets(`group:${typed} `, names.map((name, id) => group(id, name)));
    expect(facets.map(facet => facet.label)).toEqual(label ? [`group:${label}`] : []);
  });

  it.each(['ada', 'colour:red', 'prefix-tag:inv'])('leaves %s in people search', text => {
    expect(typedFacet(text)).toBeNull();
  });

  it('can replace an unknown group without losing following text', () => {
    expect(typedFacet('group:missing ada')).toEqual({ field: 'group', partial: 'missing', finished: true, rest: 'ada' });
  });

  it.each([
    ['Overdue', 'overdue', 'Overdue'], ['due', 'due', 'Due'],
    ['listed', 'listed', 'On a contact list'], ['none', 'no_list', 'No contact list'],
  ])('maps touch:%s to Directory cadence and suppresses Show all', async (word, cadence, label) => {
    const { facets } = takeFacets(`touch:${word} `, groups);
    const rows = await facetValues(createAPIClient(), 'touch', word, signal);
    expect(rows.find(row => row.label === label)?.facet).toEqual(facets[0]);
    expect(directoryFilters(facets, today)).toEqual({ cadence });
    expect(peopleListState(facets, 'ada', today)).toBeNull();
  });

  it.each([
    ['<30D', today, '2026-11-03'], ['<2w', today, '2026-11-19'],
    ['>6m', today, '2026-06-02'], ['>1m', '2024-03-31', '2024-02-28'],
    ['>1y', '2024-02-29', '2023-02-27'],
  ])('applies %s on %s with inclusive Directory endpoints', (range, day, boundary) => {
    const { facets } = takeFacets(`contacted:${range} `, groups);
    const recent = range.startsWith('<');
    expect(directoryFilters(facets, day)).toEqual(recent
      ? { last_contact_after: boundary + 'T00:00:00Z' }
      : { last_contact_before: boundary + 'T23:59:59.999999999Z' });
    expect(peopleListState(facets, '', day)).toMatchObject({
      directoryLastContactAfter: recent ? boundary : '', directoryLastContactBefore: recent ? '' : boundary,
    });
  });

  it('combines the filters and clears unrelated People filters and selection', () => {
    const { facets } = takeFacets('company:Example group:"Angel investors" tag:investor ', groups);
    expect(directoryFilters(facets, today)).toEqual({ organization: 'Example', category: 'investor', group: 4 });
    expect(peopleListState(facets, ' ada ', today)).toEqual({
      workspace: 'relationships', relationshipFacet: 'people', identityQuery: 'ada',
      directoryOrganization: 'Example', directoryCategory: 'investor', directoryGroup: 4,
      relationshipSaved: true, relationshipShowAll: false, relationshipCadence: '', relationshipDueWithinDays: null,
      directoryContactState: '', directoryPrimaryChannel: '', directoryLastContactAfter: '', directoryLastContactBefore: '',
      peopleDuplicates: false, directoryPersonID: null, relationshipTarget: null, relationshipFiles: false,
    });
  });
});

describe('facetValues', () => {
  it.each([
    ['company', 'Ex', '/api/v1/organizations', { organizations: [{ name: 'Example Labs' }] }, 'Example Labs'],
    ['group', 'INV', '/api/v1/person-groups', { groups: [{ id: 4, name: 'Angel investors' }, { id: 5, name: 'Board' }] }, 'Angel investors'],
    ['tag', 'mec', '/api/v1/people/categories', { categories: [
      { value: 'mécène', person_count: 2 }, { value: 'other', person_count: 1 },
    ] }, 'mécène'],
  ] as const)('narrows %s choices and produces the same pill as typing', async (field, partial, path, data, label) => {
    let requested: URL | undefined;
    const client = createAPIClient(async input => {
      requested = new URL((input as Request).url);
      return Response.json(data);
    });
    const rows = await facetValues(client, field, partial, signal);
    expect(requested?.pathname).toBe(path);
    if (field === 'company') expect(Object.fromEntries(requested!.searchParams)).toEqual({ q: partial, limit: '20' });
    expect(rows.map(row => row.label)).toEqual([label]);
    expect(rows.map(row => row.facet)).toEqual(takeFacets(`${field}:"${label}" `, rows).facets);
    if (field === 'tag') expect(rows[0]?.description).toBe('2 people');
  });

  it.each([['touch', 'list', ['listed', 'none']], ['contacted', '>6', ['>6m']]] as const)(
    'narrows %s presets by label or value', async (field, partial, values) => {
      const rows = await facetValues(createAPIClient(), field, partial, signal);
      expect(rows.map(row => row.facet.value)).toEqual(values);
    });

  it.each([
    ['touch', 'due', {}, ['Due', 'Overdue']],
    ['tag', 'Investor', { categories: [{ value: 'angel investor' }, { value: 'investor' }] }, ['investor', 'angel investor']],
    ['group', 'board', { groups: [{ id: 5, name: 'Advisory Board' }, { id: 4, name: 'Board' }] }, ['Board', 'Advisory Board']],
    ['company', 'example', { organizations: [{ name: 'Example Labs' }, { name: 'Example' }] }, ['Example', 'Example Labs']],
    ['group', 'Équipe', { groups: [{ id: 1, name: 'Equipe nord' }, { id: 2, name: 'Equipe' }, { id: 3, name: 'Équipe' }] },
      ['Équipe', 'Equipe', 'Equipe nord']],
  ] as const)('lists the exact %s value first', async (field, partial, data, labels) => {
    const client = createAPIClient(async () => Response.json(data));
    const rows = await facetValues(client, field, partial, signal);
    expect(rows.map(row => row.label)).toEqual(labels);
  });

  it.each(['company', 'tag', 'group'] as const)('reports a failed %s request', async field => {
    const client = createAPIClient(async () => Response.json({}, { status: 500 }));
    await expect(facetValues(client, field, '', signal)).rejects.toThrow();
  });
});
