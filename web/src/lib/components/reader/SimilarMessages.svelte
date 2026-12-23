<script lang="ts">
  import { getContext } from 'svelte';
  import { Button, overlayScrollbars, Spinner } from '@kenn-io/kit-ui';
  import type { APIClient } from '../../api/client';
  import { findSimilarMessages } from '../../api/generated/api/api';
  import type { MessageSummary } from '../../api/generated/models';
  import { createStaleRequestGuard } from '../../archive/stale-request';
  import { staleSearchMessage } from '../../search/modes';
  import { formatShortDate } from '../../util/format';

  let { client, messageID }: { client: APIClient; messageID: number } = $props();

  const openSearchSettings = getContext<(() => void) | undefined>('msgvault:open-search-settings');

  let open = $state(false);
  let loading = $state(false);
  let failure = $state<{ code?: string; message?: string }>();
  let messages = $state<MessageSummary[]>();

  const freshness = createStaleRequestGuard();
  let controller: AbortController | undefined;

  // Another message opens a fresh panel, and leaving cancels any request.
  $effect(() => {
    void messageID;
    void client;
    open = false;
    loading = false;
    failure = undefined;
    messages = undefined;
    return () => {
      freshness.invalidate();
      controller?.abort();
      controller = undefined;
    };
  });

  async function load(): Promise<void> {
    const generation = freshness.begin();
    controller?.abort();
    const request = new AbortController();
    controller = request;
    loading = true;
    failure = undefined;
    messages = undefined;
    try {
      const { data, error, response } = await findSimilarMessages(
        { message_id: messageID, exclude_conversation: true },
        { ...client, signal: request.signal }
      );
      freshness.commit(generation, () => {
        if (data && response.ok) messages = data.messages;
        else failure = { code: error?.error, message: error?.message };
      });
    } catch {
      freshness.commit(generation, () => {
        failure = {};
      });
    } finally {
      freshness.commit(generation, () => {
        loading = false;
        controller = undefined;
      });
    }
  }

  // Every open asks again, so the list never shows what an earlier sync has since changed.
  function toggle(): void {
    open = !open;
    if (open) void load();
    else {
      freshness.invalidate();
      controller?.abort();
      controller = undefined;
      loading = false;
    }
  }
</script>

<Button size="sm" surface="soft" label="Similar messages" ariaExpanded={open} onclick={toggle} />

{#if open}
  <section class="similar-messages" aria-label="Messages similar to this one" {@attach overlayScrollbars({ axis: 'y' })}>
    {#if loading}
      <p class="state" role="status"><span aria-hidden="true"><Spinner size={14} label="" /></span> Loading similar messages…</p>
    {:else if failure?.code === 'vector_not_enabled' || failure?.code === 'index_stale'}
      <div class="state" role="status">
        <span>{failure.code === 'index_stale' ? staleSearchMessage(failure.message) : 'Search by meaning is off.'}</span>
        {#if openSearchSettings}<Button size="sm" surface="soft" label="Open Settings" onclick={openSearchSettings} />{/if}
      </div>
    {:else if failure?.code === 'message_not_embedded'}
      <p class="state" role="status">This message isn't in the semantic index.</p>
    {:else if failure}
      <div class="state" role="alert">
        <span>{failure.message || "Couldn't load similar messages."}</span>
        <Button size="sm" surface="soft" label="Retry" onclick={() => void load()} />
      </div>
    {:else if messages?.length === 0}
      <p class="state" role="status">No similar messages in other conversations.</p>
    {:else if messages}
      <ul>
        {#each messages as message (message.id)}
          <li class="row">
            <a class="subject" href={`/messages/${message.id}`}>{message.subject || message.snippet || '(no subject)'}</a>
            <span class="sender">{message.from_name || message.from}</span>
            <time datetime={message.sent_at} data-mono>{formatShortDate(message.sent_at)}</time>
          </li>
        {/each}
      </ul>
    {/if}
  </section>
{/if}

<style>
  /* The order keeps both panel buttons above whichever panel is open. */
  .similar-messages {
    order: 1;
    flex: 1 1 100%;
    min-width: 0;
    max-height: 320px;
    margin-top: calc(var(--space-3) - var(--space-2));
    padding: var(--space-3) 0;
    overflow-y: auto;
    border-block: 1px solid var(--border-muted);
    font-size: var(--font-size-sm);
  }

  .state {
    display: flex;
    align-items: center;
    gap: var(--space-2);
    margin: 0;
    color: var(--text-secondary);
  }

  ul {
    display: grid;
    gap: var(--space-2);
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .row {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    column-gap: var(--space-3);
    row-gap: var(--space-1);
  }

  .subject {
    flex: 1 1 16rem;
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .sender {
    min-width: 0;
    overflow-wrap: anywhere;
    color: var(--text-secondary);
    font-size: var(--font-size-xs);
  }

  time {
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  }

  /* Every row breaks alike: subject, then the date beside a sender that wraps within itself. */
  @media (max-width: 640px) {
    .subject { flex-basis: 100%; }
    .sender { flex: 1 1 0; max-width: max-content; }
  }
</style>
