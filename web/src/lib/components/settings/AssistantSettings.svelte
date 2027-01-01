<script lang="ts">
  import { CodeBlock, CopyValue, HarnessIcon, SegmentedControl, type HarnessIconId } from '@kenn-io/kit-ui';
  import {
    ASSISTANT_CLIENTS,
    assistantSetup,
    defaultPlace,
    mcpEndpoint,
    type AssistantAccess,
    type AssistantClientID,
    type AssistantPlace,
  } from '../../settings/assistants';
  import InlineNotice from '../common/InlineNotice.svelte';

  let { origin, hostname }: { origin: string; hostname: string } = $props();

  const ICONS: Partial<Record<string, HarnessIconId>> = {
    'claude-code': 'claude',
    codex: 'openai',
    'claude-desktop': 'claude',
    cursor: 'cursor',
    vscode: 'vscode',
    antigravity: 'antigravity',
  };
  const clients = ASSISTANT_CLIENTS.map(({ id, label }) => ({ value: id, label }));

  let client = $state<AssistantClientID>('claude-code');
  let chosenPlace = $state<AssistantPlace>();
  let access = $state<AssistantAccess>('read');
  const places = $derived(ASSISTANT_CLIENTS.find(({ id }) => id === client)!.places);
  // A client with one place shows it without forgetting the choice for the others.
  const place = $derived(places.length === 1 ? places[0]! : (chosenPlace ?? defaultPlace(hostname)));
  const remote = $derived(place === 'remote');
  const endpoint = $derived(mcpEndpoint(origin, access));
  const setup = $derived(assistantSetup(client, place, access, origin));
  const keyNote =
    'Before you use this setup, set MSGVAULT_API_KEY on the other device to the owner API key. msgvault reads that key from its environment, or from api_key, api_key_file or api_key_env under [server] in config.toml. Otherwise, unless allow_insecure is on, it uses tokens/server-api-key in the data folder, created when it first listens on a network address. If there is no key, set api_key and restart msgvault, because this address refuses every request without one.';
  const note = $derived(
    !remote
      ? 'msgvault mcp can already make some changes. Flags such as --allow-profile-writes, added to the mcp arguments, allow more.'
      : access === 'read'
        ? 'The /mcp address is read-only.'
        : '/mcp/writes needs msgvault serve --mcp-allow-writes. Some write tools also need their own --mcp-allow-* flag. Some also need a client that uses MCP protocol 2026-07-28 or newer; older clients don’t get them or can’t run them.',
  );
</script>

<div class="assistants">
  <div class="choice">
    <span class="choice__label">Where do you use it?</span>
    <SegmentedControl
      ariaLabel="Where do you use it?"
      options={clients}
      value={client}
      onchange={(value) => (client = value as AssistantClientID)}
    >
      {#snippet segment(option)}
        {@const icon = ICONS[option.value]}
        {#if icon}<HarnessIcon harness={icon} size={14} decorative />{/if}
        <span>{option.label}</span>
      {/snippet}
    </SegmentedControl>
  </div>

  {#if places.length > 1}
    <div class="choice">
      <span class="choice__label">Connect from</span>
      <SegmentedControl
        ariaLabel="Connect from"
        options={[{ value: 'local', label: 'msgvault’s computer' }, { value: 'remote', label: 'Another device' }]}
        value={place}
        onchange={(value) => (chosenPlace = value as AssistantPlace)}
      />
    </div>
  {/if}

  {#if remote}
    {#if defaultPlace(hostname) === 'local'}
      <InlineNotice tone="warning" message="This address works only on msgvault’s computer. Open msgvault at the address the other device uses." />
    {/if}
    <div class="choice">
      <span class="choice__label">Access</span>
      <SegmentedControl
        ariaLabel="Access"
        options={[{ value: 'read', label: 'Read only' }, { value: 'write', label: 'Read and write' }]}
        value={access}
        onchange={(value) => (access = value as AssistantAccess)}
      />
    </div>
    <div class="choice">
      <span class="choice__label">Address</span>
      <CopyValue value={endpoint} label="address" wrap />
    </div>
  {/if}

  <div class="setup">
    {#if remote}<p>{keyNote}</p>{/if}
    <p>{setup.steps}</p>
    {#if setup.install}<a href={setup.install.href}>{setup.install.label}</a>{/if}
    {#key setup.code}
      <CodeBlock code={setup.code} language={setup.language} copyLabel="Copy setup" wrap />
    {/key}
  </div>

  <InlineNotice tone="info" message={note} live={false} />
</div>

<style>
  .assistants {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--section-gap);
    min-width: 0;
  }
  /* The label takes the free width, so the control sits right; a wrapped
     control starts under its label, as the other Settings rows do. */
  .choice {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight) var(--section-gap);
    min-width: 0;
  }
  .choice__label {
    flex: 1 1 12rem;
    color: var(--text-primary);
    font-size: var(--type-body-size);
    line-height: var(--type-body-line);
  }
  /* The choices can take more than one line on a phone, so the track grows. */
  .assistants .choice :global(.kit-segmented.kit-segmented) {
    flex-wrap: wrap;
    height: auto;
    max-width: 100%;
  }
  .choice :global(.kit-segmented__btn) {
    min-height: calc(var(--control-h) - 4px);
    gap: var(--space-3);
  }
  .setup {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--control-gap);
    min-width: 0;
  }
  p {
    margin: 0;
    color: var(--text-muted);
    font-size: var(--type-small-size);
    line-height: var(--type-small-line);
    overflow-wrap: anywhere;
  }
  a {
    justify-self: start;
    color: var(--link-ink);
    font-size: var(--type-body-size);
    line-height: var(--type-body-line);
  }
</style>
