<script lang="ts">
  import type { APIClient } from '../../api/client';
  import { listDirectoryPeople, listPersonGroupsForPerson } from '../../api/generated/api/api';
  import { directorySearch, type PalettePerson } from '../../commands/people-palette';
  import { cadenceLabel } from '../../directory/labels';
  import { compactDate } from '../../util/dates';

  let { client, person }: { client: APIClient; person: PalettePerson } = $props();

  let groups = $state.raw<string[]>();
  let found = $state.raw<PalettePerson['summary']>();
  let failed = $state(false);
  const summary = $derived(person.summary ?? found);
  const lines = $derived([
    ['Organizations', summary?.organizations.join(', ')],
    ['Tags', summary?.categories.join(', ')],
    ['Groups', groups?.join(', ')],
    ['Contact list', summary?.cadence && cadenceLabel(summary.cadence)],
    ['Last contact', summary?.last_contact_at && compactDate(summary.last_contact_at)],
  ].filter((line): line is [string, string] => !!line[1]));

  $effect(() => {
    const { id, label, summary: known } = person;
    const controller = new AbortController();
    const { signal } = controller;
    groups = found = undefined;
    failed = false;
    const fail = () => { if (!signal.aborted) failed = true; };
    listPersonGroupsForPerson({ id }, { ...client, signal }).then(({ data }) => {
      if (signal.aborted) return;
      if (data) groups = data.groups.map((group) => group.name);
      else fail();
    }, fail);
    // A recent person is only a name, so the Directory is asked for the rest.
    if (!known) {
      listDirectoryPeople({ limit: 100, ...directorySearch(label) }, { ...client, signal }).then(({ data }) => {
        if (signal.aborted) return;
        found = data?.people.find((other) => other.id === id);
        if (!found) fail();
      }, fail);
    }
    return () => controller.abort();
  });
</script>

<div class="peek">
  <strong>{person.label}</strong>
  {#if lines.length}
    <dl>
      {#each lines as [term, value] (term)}
        <dt>{term}</dt>
        <dd>{value}</dd>
      {/each}
    </dl>
  {/if}
  {#if failed}<p>Couldn't load the rest</p>{/if}
</div>

<style>
  .peek { display: flex; flex-direction: column; gap: var(--space-group); overflow-wrap: anywhere; }
  dl { display: grid; grid-template-columns: auto minmax(0, 1fr); gap: var(--space-1) var(--space-group); margin: 0; }
  dt, p { margin: 0; color: var(--text-muted); }
  dd { margin: 0; }
</style>
