import { expect, it } from 'vitest';
import { defaultExploreURLState, parseExploreURLState, serializeExploreURLState } from '../../explore/state.svelte';
import { cadenceDestination } from './navigation';

it('opens ranked People with just the cadence filter', () => {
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
  const destination = { ...previous, ...cadenceDestination('ok') };
  // Asserted here: parsing drops the due window for any cadence but due.
  expect(destination.relationshipDueWithinDays).toBeNull();
  const restored = parseExploreURLState(serializeExploreURLState(destination));
  expect(restored).toMatchObject({
    workspace: 'relationships', relationshipFacet: 'people', relationshipSort: 'closest',
    relationshipShowAll: true, relationshipCadence: 'ok',
    relationshipTarget: null, directoryPersonID: null, relationshipFiles: false,
    relationshipSaved: false, peopleDuplicates: false, query: '', identityQuery: '', directoryQuery: '', filters: [],
    directoryContactState: '', directoryCategory: '', directoryOrganization: '',
    directoryPrimaryChannel: '', directoryLastContactAfter: '', directoryLastContactBefore: '',
  });
});
