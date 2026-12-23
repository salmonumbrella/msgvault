<script lang="ts">
  import { onDestroy } from 'svelte';
  import { Spinner } from '@kenn-io/kit-ui';
  import type { APIClient } from '../../api/client';
  import type { SourceStatus } from '../../api/generated/models';
  import { reconnectGmail, type SignInPage } from '../../sources/mail-account';
  import Dialog from '../common/Dialog.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import SignInAddress from './SignInAddress.svelte';

  let { client, source, onclose, ondone }: {
    client: APIClient;
    source: SourceStatus;
    onclose: () => void;
    ondone: () => void;
  } = $props();

  let page = $state<SignInPage>();
  let address = $state('');
  let pasted = $state<SignInAddress>();
  let sending = $state(false);
  let error = $state('');
  // Closing the dialog or starting over cancels the sign-in on the daemon.
  let attempt = new AbortController();
  onDestroy(() => attempt.abort());
  void start();

  const message = (cause: unknown) => (cause instanceof Error && cause.message ? cause.message : 'Google sign-in failed');

  async function start(): Promise<void> {
    const current = (attempt = new AbortController());
    page = undefined;
    address = error = '';
    sending = false;
    try {
      await reconnectGmail(client, source.id, value => { page = value; }, current.signal);
      if (!current.signal.aborted) ondone();
    } catch (cause) {
      if (current.signal.aborted) return;
      current.abort();
      error = message(cause);
    }
  }

  function primary(): void {
    if (error) void start();
    else if (address.trim()) void pasted?.finish();
    else window.open(page!.url, '_blank', 'noreferrer');
  }
</script>

<Dialog title={`Reconnect ${source.identifier}`} {onclose}
  primaryLabel={error ? 'Try again' : address.trim() ? 'Finish' : 'Open sign-in page'}
  primaryDisabled={!error && (!page || sending)} onprimary={primary}>
  <div class="steps">
    {#if error}<InlineNotice message={error} />
    {:else}
      <p class="waiting"><Spinner size={12} label="Waiting for sign-in" /><span role="status">Waiting for Google sign-in</span></p>
      {#if page?.loopback}
        <SignInAddress bind:this={pasted} bind:address bind:sending {client} provider="Google" url={page.url} />
      {/if}
    {/if}
  </div>
</Dialog>

<style>
  /* Same steps as Add source, 16 apart. */
  .steps { display: grid; gap: var(--space-pane); min-width: 0; }
  .waiting { display: flex; align-items: center; gap: var(--space-tight); }
  p { margin: 0; color: var(--text-secondary); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
</style>
