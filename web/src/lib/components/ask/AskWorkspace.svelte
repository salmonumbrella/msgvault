<script lang="ts">
  import { Button, Card, Chip, EmptyState, isComposingKey, PageHeader, SearchInput, Spinner } from '@kenn-io/kit-ui';
  import type { APIClient } from '../../api/client';
  import { askPeople } from '../../api/generated/api/api';
  import type { AskAnswer } from '../../api/generated/models';
  import { errorMessage } from '../../api/session.svelte';
  import { ASK_MIN_LENGTH, canAsk, generalLabels } from '../../ask';
  import { sentenceCase } from '../../explore/labels';
  import IdentityAvatar from '../common/IdentityAvatar.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import MatchedText from './MatchedText.svelte';

  let { client, question, onAsk, onOpenPerson, inputEl = $bindable() }: {
    client: APIClient;
    question: string;
    onAsk: (question: string) => void;
    onOpenPerson: (id: number) => void;
    inputEl?: HTMLInputElement;
  } = $props();

  let draft = $state('');
  let attempt = $state(0);
  let answer = $state.raw<AskAnswer>();
  let failure = $state<string>();

  $effect(() => {
    void attempt;
    draft = question;
    answer = undefined;
    failure = undefined;
    if (!canAsk(question)) return;

    const abort = new AbortController();
    void askPeople({ question }, { ...client, signal: abort.signal }).then(({ data, error }) => {
      if (abort.signal.aborted) return;
      if (!data) throw error;
      answer = data;
    }).catch(error => {
      if (!abort.signal.aborted) failure = errorMessage(error, 'The request failed.');
    });
    return () => abort.abort();
  });

  function ask(text: string): void {
    const trimmed = text.trim();
    if (trimmed === question) attempt++;
    else onAsk(trimmed);
  }

  function clear(): void {
    if (question) onAsk('');
  }

  function matchCount({ results, total }: AskAnswer): string {
    const prefix = results.length < total ? `${results.length} of ` : '';
    return `${prefix}${total.toLocaleString('en-US')} ${total === 1 ? 'match' : 'matches'}`;
  }

  function handleKeydown(event: KeyboardEvent & { currentTarget: HTMLUListElement }): void {
    if (event.metaKey || event.ctrlKey || event.altKey) return;
    const cards = Array.from(event.currentTarget.querySelectorAll('button'));
    const index = cards.findIndex(card => card === event.target);
    if (index < 0) return;
    let next: number;
    if (event.key === 'ArrowDown' || event.key === 'j') next = index + 1;
    else if (event.key === 'ArrowUp' || event.key === 'k') next = index - 1;
    else if (event.key === 'Home') next = 0;
    else if (event.key === 'End') next = cards.length - 1;
    else return;
    event.preventDefault();
    event.stopPropagation();
    cards[next]?.focus();
  }
</script>

<main aria-label="Ask" class="touch-controls">
  <PageHeader title="Ask" />
  <form onsubmit={(event) => { event.preventDefault(); ask(draft); }}>
    <SearchInput
      bind:inputEl bind:value={draft}
      ariaLabel="Ask about your people" placeholder="Ask about your people"
      onclear={clear}
      onkeydown={(event) => {
        if (event.key === 'Escape' && question && !isComposingKey(event)) {
          event.preventDefault();
          event.stopPropagation();
          clear();
        }
      }}
    />
    <Button type="submit">Ask</Button>
  </form>

  {#if !canAsk(question)}
    <p>Type {ASK_MIN_LENGTH} or more letters to ask</p>
  {:else if failure}
    <InlineNotice message="Could not search" details={failure} actionLabel="Try again" onaction={() => ask(question)} />
  {:else if !answer}
    <p role="status"><Spinner size={14} label="" /> Searching your people…</p>
  {:else}
    {@const general = generalLabels.get(answer.general ?? '')}
    {#each answer.understood ?? [] as facet}
      <Chip uppercase={false}>{sentenceCase(facet.kind)}: {facet.value}</Chip>
    {/each}
    {#if general}<Chip uppercase={false}>{general}</Chip>{/if}

    {#if answer.results.length === 0}
      <EmptyState role="status" title="No one matches" description="Try fewer words, or ask about a place, an organization or a category." />
    {:else}
      <p role="status">{matchCount(answer)}</p>
      {#if answer.narrow?.length}
        <h2>Narrow</h2>
        {#each answer.narrow.slice(0, 6) as option}
          <Chip interactive uppercase={false} onclick={() => ask(option.question)}>
            {sentenceCase(option.facet.kind)}: {option.facet.value} {option.count.toLocaleString('en-US')}
          </Chip>
        {/each}
      {/if}

      <!-- svelte-ignore a11y_no_noninteractive_element_interactions -- The list handles keys from its focused card buttons. -->
      <ul onkeydown={handleKeydown}>
        {#each answer.results as result (result.person.id)}
          {@const person = result.person}
          {@const label = person.display_name || `Person ${person.id}`}
          <li>
            <Card onclick={() => onOpenPerson(person.id)}>
              <IdentityAvatar {label} seed={`person:${person.id}`} size={32} />
              <span>{label}</span>
              {#if result.approximate}<Chip uppercase={false} tone="warning">Approximate</Chip>{/if}
              {#if person.organizations.length}<span>{person.organizations.join(', ')}</span>{/if}
              {#each result.matched?.slice(0, 3) ?? [] as field}
                <span>{field.label}: <MatchedText segments={field.segments} /></span>
              {/each}
              {#each person.categories as category}
                <Chip uppercase={false} tone="muted">{category}</Chip>
              {/each}
            </Card>
          </li>
        {/each}
      </ul>
    {/if}
  {/if}
</main>
