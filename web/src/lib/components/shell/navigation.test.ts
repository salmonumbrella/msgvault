import { expect, it } from 'vitest';
import { defaultExploreURLState, parseExploreURLState, serializeExploreURLState } from '../../explore/state.svelte';
import { cadenceDestination } from './navigation';

it.each(['ok', 'overdue', 'unknown', 'no_list'] as const)('opens ranked People with just the %s filter', (cadence) => {
  const previous = {
    ...defaultExploreURLState,
    workspace: 'pulse' as const,
    relationshipFacet: 'domains' as const, relationshipSort: 'name' as const,
    relationshipTarget: 'cluster:3', directoryPersonID: 3, relationshipFiles: true,
    relationshipSaved: true, peopleDuplicates: true, relationshipDueWithinDays: 7,
    query: 'invoice', identityQuery: 'Ada', directoryQuery: 'Ada',
    filters: [{ dimension: 'source' as const, values: ['1'] }],
    directoryContactState: 'active', directoryCategory: 'work', directoryOrganization: 'Example',
    directoryPrimaryChannel: 'email', directoryLastContactAfter: '2026-01-01', directoryLastContactBefore: '2026-02-01',
  };
  const destination = { ...previous, ...cadenceDestination(cadence) };
  const restored = parseExploreURLState(serializeExploreURLState(destination));
  expect(restored).toMatchObject({
    workspace: 'relationships', relationshipFacet: 'people', relationshipSort: 'closest',
    relationshipShowAll: true, relationshipCadence: cadence, relationshipDueWithinDays: null,
    relationshipTarget: null, directoryPersonID: null, relationshipFiles: false,
    relationshipSaved: false, peopleDuplicates: false, query: '', identityQuery: '', directoryQuery: '', filters: [],
    directoryContactState: '', directoryCategory: '', directoryOrganization: '',
    directoryPrimaryChannel: '', directoryLastContactAfter: '', directoryLastContactBefore: '',
  });
});
