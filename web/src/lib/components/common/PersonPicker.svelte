<script lang="ts">
  import { listDirectoryPeople as generatedListDirectoryPeople } from '../../api/generated/api/api';
  import {
    debounce,
    type TypeaheadOption,
  } from '@kenn-io/kit-ui';
  import { onDestroy } from 'svelte';
  import type { APIClient } from '../../api/client';
  import type { DirectoryPerson } from '../../directory/models';
  import FieldPicker from './FieldPicker.svelte';
  import IdentityAvatar from './IdentityAvatar.svelte';

  const SEARCH_LIMIT = 20;
  const SEARCH_DEBOUNCE_MS = 250;

  interface Props {
    client: APIClient;
    value: number | null;
    onselect: (id: number, label: string) => void;
    excludeIDs?: readonly number[];
    panelAnchor?: HTMLElement;
    title?: string;
    ariaDescribedby?: string;
    disabled?: boolean;
  }

  let { client, value, onselect, excludeIDs = [], panelAnchor, title = 'Person', ariaDescribedby, disabled = false }: Props = $props();

  let people = $state<DirectoryPerson[]>([]);
  let searching = $state(false);
  let searchError = $state('');
  let lookupQuery: string | undefined;
  let searchText = $state('');
  let searchAbort: AbortController | undefined;
  let searchGeneration = 0;
  const peopleOptions = $derived(
    people.filter(person => !excludeIDs.includes(person.id)).map(
      (person): TypeaheadOption => ({
        name: String(person.id),
        label: person.display_name?.trim() || 'Unnamed person',
        meta: person.organizations.join(', '),
      }),
    ),
  );
  const debouncedSearch = debounce((value: string) => void searchPeople(value), SEARCH_DEBOUNCE_MS);

  onDestroy(() => {
    debouncedSearch.cancel();
    searchAbort?.abort();
  });

  async function searchPeople(value: string): Promise<void> {
    const query = value.trim();
    searchAbort?.abort();
    const abort = new AbortController();
    searchAbort = abort;
    const generation = ++searchGeneration;
    searching = true;
    searchError = '';
    try {
      const response = await generatedListDirectoryPeople(
        { ...(query ? { q: query } : {}), sort: 'last_contact_desc', limit: SEARCH_LIMIT },
        {
          ...client,
          signal: abort.signal,
        },
      );
      if (abort.signal.aborted || generation !== searchGeneration) return;
      if (response.data) {
        people = response.data.people ?? [];
      } else {
        searchError = failureMessage(response.error, response.response.status);
      }
    } catch (cause: unknown) {
      if (!abort.signal.aborted && generation === searchGeneration) searchError = failureMessage(cause, 0);
    } finally {
      if (generation === searchGeneration) searching = false;
    }
  }
  function handleQuery(value: string): void {
    const query = value.trim();
    searchText = query;
    if (query === lookupQuery && !searchError) return;
    debouncedSearch.cancel();
    searchAbort?.abort();
    searchGeneration++;
    lookupQuery = query;
    people = [];
    searchError = '';
    searching = true;
    if (query) debouncedSearch(query);
    else void searchPeople('');
  }

  function failureMessage(value: unknown, status: number): string {
    if (typeof value === 'object' && value !== null && 'message' in value && typeof value.message === 'string')
      return value.message;
    if (value instanceof Error && value.message) return value.message;
    return status ? `The server answered ${status}.` : 'No response from the server.';
  }
</script>

<FieldPicker remote options={peopleOptions} value={value === null ? '' : String(value)}
  {panelAnchor} {disabled} {ariaDescribedby}
  fallbackLabel={title} placeholder={title}
  emptyLabel={searchError ? '' : searchText ? `No one matches “${searchText}”` : 'No other saved people'}
  loading={searching} loadingLabel="Searching…" onquery={handleQuery} error={searchError ? "Couldn't search people." : ''} errorDetails={searchError} onretry={() => void searchPeople(searchText)}
  onselect={name => onselect(Number(name), peopleOptions.find(option => option.name === name)?.label ?? name)}>
  {#snippet icon(option)}<IdentityAvatar label={option.label} seed={option.name} size={24} />{/snippet}
</FieldPicker>
