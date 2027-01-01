<script lang="ts">
  import { Button, Card, Chip, EmptyState, isComposingKey, overlayScrollbars, PageHeader, SearchInput, Spinner } from '@kenn-io/kit-ui';
  import MapPin from '@lucide/svelte/icons/map-pin';
  import { tick } from 'svelte';
  import type { APIClient } from '../../api/client';
  import { askPeople } from '../../api/generated/api/api';
  import type { AskAnswer } from '../../api/generated/models';
  import { errorMessage } from '../../api/session.svelte';
  import { ASK_MIN_LENGTH, canAsk, generalLabels } from '../../ask';
  import { sentenceCase } from '../../explore/labels';
  import IdentityAvatar from '../common/IdentityAvatar.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import MatchedText from './MatchedText.svelte';

  let { client, question, activeRow = null, onAsk, onOpenPerson, onShowOnMap, inputEl = $bindable() }: {
    client: APIClient;
    question: string;
    activeRow?: string | null;
    onAsk: (question: string) => void;
    onOpenPerson: (id: number) => void;
    onShowOnMap: (ids: number[]) => void;
    inputEl?: HTMLInputElement;
  } = $props();

  // The box follows the address; Try again leaves the words typed since.
  let draft = $derived(question);
  let attempt = $state(0);
  let answer = $state.raw<AskAnswer>();
  let failure = $state<string>();
  let list = $state<HTMLUListElement>();
  let content = $state<HTMLDivElement>();
  let summary = $state<HTMLDivElement>();

  $effect(() => {
    void attempt;
    answer = undefined;
    failure = undefined;
    if (!canAsk(question)) return;

    const abort = new AbortController();
    void askPeople({ question }, { ...client, signal: abort.signal }).then(async ({ data, error }) => {
      if (abort.signal.aborted) return;
      if (!data) throw error;
      answer = data;
      await tick();
      // Back from a person or the map returns to what opened it, unless the user has put focus somewhere.
      if (abort.signal.aborted || document.activeElement !== document.body) return;
      const index = data.results.findIndex(result => `person:${result.person.id}` === activeRow);
      (activeRow === 'map' ? summary?.querySelector('button') : list?.querySelectorAll('button')[index])?.focus();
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

  // Narrow and Try again remove themselves, so focus waits on the answer area, which stays.
  function askFromAnswer(text: string): void {
    content?.focus();
    ask(text);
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

<main aria-label="Ask" class="ask touch-controls">
  <div class="heading"><PageHeader title="Ask" /></div>

  <form class="controls" role="search" aria-label="Ask about your people" onsubmit={(event) => { event.preventDefault(); ask(draft); }}>
    <div class="question">
      <SearchInput
        block
        bind:inputEl bind:value={draft}
        ariaLabel="Ask about your people" placeholder="Ask about your people"
        onclear={clear}
        onkeydown={(event) => {
          if (event.key === 'Escape' && question && !isComposingKey(event)) {
            event.preventDefault();
            clear();
          }
        }}
      />
    </div>
    <Button type="submit" label="Ask" surface="soft" />
  </form>

  <div class="body" {@attach overlayScrollbars({ axis: 'y' })}>
    <div bind:this={content} class="content" tabindex="-1">
      {#if !canAsk(question)}
        <p class="state">Type {ASK_MIN_LENGTH} or more letters to ask</p>
      {:else if failure}
        <InlineNotice message="Could not search" details={failure} actionLabel="Try again" onaction={() => askFromAnswer(question)} />
      {:else if !answer}
        <p class="state" role="status"><span aria-hidden="true"><Spinner size={14} label="" /></span> Searching your people…</p>
      {:else}
        {@const general = generalLabels.get(answer.general ?? '')}
        {#if answer.understood?.length || general}
          <div class="chips">
            {#each answer.understood ?? [] as facet}
              <Chip tone="info" uppercase={false}><span class="chip-text">{sentenceCase(facet.kind)}: {facet.value}</span></Chip>
            {/each}
            {#if general}<Chip tone="info" uppercase={false}>{general}</Chip>{/if}
          </div>
        {/if}

        {#if answer.results.length === 0}
          <EmptyState role="status" title="No one matches" description="Try fewer words, or ask about a place, an organization or a category." />
        {:else}
          {@const ids = answer.results.map(result => result.person.id)}
          <div bind:this={summary} class="summary">
            <p class="count" role="status">{matchCount(answer)}</p>
            <Button size="sm" surface="soft" label="Show on map" onclick={() => onShowOnMap(ids)}><MapPin size={14} aria-hidden="true" /></Button>
          </div>
          {#if answer.narrow?.length}
            <div class="chips">
              <h2>Narrow</h2>
              {#each answer.narrow as option}
                <Chip interactive tone="neutral" uppercase={false} onclick={() => askFromAnswer(option.question)}>
                  <span class="chip-text">{sentenceCase(option.facet.kind)}: {option.facet.value} {option.count.toLocaleString('en-US')}</span>
                </Chip>
              {/each}
            </div>
          {/if}

          <!-- svelte-ignore a11y_no_noninteractive_element_interactions -- The list handles keys from its focused card buttons. -->
          <ul bind:this={list} onkeydown={handleKeydown}>
            {#each answer.results as result (result.person.id)}
              {@const person = result.person}
              {@const label = person.display_name || `Person ${person.id}`}
              <li>
                <Card onclick={() => onOpenPerson(person.id)}>
                  <span class="person">
                    <IdentityAvatar {label} seed={`person:${person.id}`} size={32} />
                    <span class="text">
                      <span class="line">
                        <span class="name">{label}</span>
                        {#if result.approximate}<Chip size="sm" uppercase={false} tone="warning"><span class="chip-text">Approximate</span></Chip>{/if}
                      </span>
                      {#if person.organizations.length}<span class="organizations">{person.organizations.join(', ')}</span>{/if}
                      {#each result.matched ?? [] as field}
                        <span class="matched">{field.label}: <MatchedText segments={field.segments} /></span>
                      {/each}
                      {#if person.categories.length}
                        <span class="categories">
                          {#each person.categories as category}
                            <Chip size="sm" uppercase={false} tone="muted"><span class="chip-text">{category}</span></Chip>
                          {/each}
                        </span>
                      {/if}
                    </span>
                  </span>
                </Card>
              </li>
            {/each}
          </ul>
        {/if}
      {/if}
    </div>
  </div>
</main>

<style>
  /* Timeline's page: the title and the question stay put; the answer scrolls under them at a readable width. */
  .ask { display: flex; min-height: 0; height: 100%; flex-direction: column; background: var(--bg-canvas); }
  .heading { --page-header-gap: 0px; display: grid; padding: var(--space-5) var(--page-gutter) 0; }
  .controls { display: flex; align-items: center; gap: var(--control-gap); padding: var(--space-group) var(--page-gutter); border-bottom: 1px solid var(--border-muted); }
  .question { min-width: 0; max-width: 40rem; flex: 1; }
  .body { min-height: 0; flex: 1; overflow-y: auto; overflow-wrap: anywhere; }
  .content { display: flex; max-width: 56rem; flex-direction: column; gap: var(--space-group); padding: var(--space-pane) var(--page-gutter) var(--space-section); outline: none; }
  .state, .count { margin: 0; color: var(--text-muted); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .state { display: flex; align-items: center; gap: var(--space-2); }
  .summary { display: flex; align-items: center; gap: var(--space-group); }
  .chips { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-group); }
  h2 { margin: 0; color: var(--text-muted); font-size: var(--type-meta-size); font-weight: var(--font-weight-medium, 500); line-height: var(--type-meta-line); }
  ul { display: grid; grid-template-columns: minmax(0, 1fr); gap: var(--control-gap); margin: 0; padding: 0; list-style: none; }
  .chips + ul { margin-top: var(--space-tight); }
  li { display: grid; min-width: 0; }
  .person { display: flex; align-items: flex-start; gap: var(--space-box); }
  /* A name alone centers on the 32 avatar; more lines run down from its top. */
  .text { display: flex; min-width: 0; min-height: 32px; flex: 1; flex-direction: column; justify-content: center; font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  .line { display: flex; align-items: flex-start; justify-content: space-between; gap: var(--space-group); }
  .name { min-width: 0; font-size: var(--type-body-size); line-height: var(--type-body-line); font-weight: var(--font-weight-medium, 500); }
  .line > :global(.kit-chip) { flex: none; }
  .organizations { color: var(--text-muted); }
  .matched { color: var(--text-secondary); }
  .categories { display: flex; flex-wrap: wrap; gap: var(--space-tight); margin-top: var(--space-tight); }
  /* A long saved value wraps inside its chip, as it does in the card's other lines. One line stays a pill;
   * the capped corners keep several lines from turning into an oval. */
  .chip-text { display: block; line-height: 1.3; overflow-wrap: anywhere; white-space: normal; text-align: start; }
  .chips :global(.kit-chip.kit-chip), .line :global(.kit-chip.kit-chip), .categories :global(.kit-chip.kit-chip) { padding-block: var(--space-1); }
  .chips :global(.kit-chip.kit-chip) { padding-inline: var(--space-box); border-radius: var(--space-section); }
  .categories :global(.kit-chip.kit-chip) { border-radius: var(--space-box); }

  /* A touch screen's buttons are 44 high (app.css), so the question box is too. */
  @media (hover: none), (pointer: coarse) {
    .controls { --kit-control-height: 44px; }
    /* kit-ui enlarges chip text on touch screens; keep it the size of the lines around it. */
    .chips :global(.kit-chip.kit-chip), .line :global(.kit-chip.kit-chip), .categories :global(.kit-chip.kit-chip) { font-size: var(--type-meta-size); }
  }

  /* On a phone the typed question is 16, so iOS doesn't zoom on focus. */
  @media (max-width: 640px) {
    .question :global(.kit-text-input) { font-size: var(--field-text-size); }
  }
</style>
