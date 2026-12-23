<script lang="ts">
  import { onDestroy } from 'svelte';
  import { TextInput } from '@kenn-io/kit-ui';
  import type { APIClient } from '../../api/client';
  import { returnSignInAnswer, signInAnswer } from '../../sources/mail-account';

  let { client, provider, url, address = $bindable(''), sending = $bindable(false) }: {
    client: APIClient;
    provider: 'Google' | 'Microsoft';
    /** The sign-in page whose answer this field takes. */
    url: string;
    address?: string;
    sending?: boolean;
  } = $props();

  const params = $derived(new URL(url).searchParams);
  let addressError = $state('');
  const sent = new AbortController();
  onDestroy(() => sent.abort());
  // Microsoft's second approval brings a new page, which an earlier address can't answer.
  $effect.pre(() => {
    void url;
    address = addressError = '';
    sending = false;
  });

  export async function finish(): Promise<void> {
    const answer = signInAnswer(address);
    if (!answer) {
      addressError = 'That address has no sign-in code. Copy the whole address of the localhost page.';
      return;
    }
    // The daemon takes an answer for any waiting sign-in, so send only this page's.
    if (answer.state !== params.get('state')) {
      addressError = 'That address is from another sign-in. Clear it or paste the address from this sign-in.';
      return;
    }
    addressError = '';
    sending = true;
    try {
      await returnSignInAnswer(client, answer, sent.signal);
    } catch (cause) {
      if (sent.signal.aborted) return;
      addressError = cause instanceof Error && cause.message ? cause.message : 'Could not finish sign-in';
      sending = false;
    }
  }
</script>

<div class="field">
  <label>Localhost page address<TextInput block bind:value={address} placeholder={`${params.get('redirect_uri') ?? 'http://localhost:8089/callback'}?…`} /></label>
  {#if addressError}<p role="alert">{addressError}</p>
  {:else}<p>After you approve, {provider} opens a localhost page. If it doesn't load, copy its whole address and paste it here.</p>{/if}
</div>

<style>
  /* A field's label (Meta, 600) and hint are 4 from it. */
  .field, label { display: grid; gap: var(--space-tight); min-width: 0; }
  label { color: var(--text-primary); font-size: var(--type-meta-size); font-weight: 600; line-height: var(--type-meta-line); }
  p { margin: 0; color: var(--text-secondary); font-size: var(--type-meta-size); line-height: var(--type-meta-line); }
  p[role='alert'] { color: var(--status-error-ink); }
</style>
