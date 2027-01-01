<script lang="ts">
  import { Button, Menu, MenuContent, MenuItem, MenuTrigger } from '@kenn-io/kit-ui';
  import type { ContactRoutes } from '../../people/contact-links';

  let { name, routes, touch = false, open = (href: string) => window.location.assign(href) }:
    { name: string; routes: ContactRoutes; touch?: boolean; open?: (href: string) => void } = $props();
  const actions = $derived([
    // Only touch devices are assumed able to place a call.
    { label: 'Call', routes: touch ? routes.call : [], choice: 'a number' },
    { label: 'Message', routes: routes.message, choice: 'a number' },
    { label: 'Email', routes: routes.email, choice: 'an address' }
  ].filter(action => action.routes.length));
</script>

{#if actions.length}
  <div class="quick-actions" class:touch-controls={touch} role="group" aria-label="Quick actions">
    {#each actions as action (action.label)}
      {#if action.routes.length === 1}
        <Button class="quick-action" surface="soft" size={touch ? 'lg' : 'md'} label={action.label} ariaLabel={`${action.label} ${name}`} onclick={() => open(action.routes[0].href)} />
      {:else}
        <Menu class="quick-action-menu">
          <MenuTrigger class="quick-action" ariaLabel={`${action.label} ${name}, choose ${action.choice}`}>{action.label}</MenuTrigger>
          <MenuContent ariaLabel={`${action.label} ${name}`}>
            {#each action.routes as route (route.href)}
              <MenuItem textValue={route.label} onselect={() => open(route.href)}>{route.label}</MenuItem>
            {/each}
          </MenuContent>
        </Menu>
      {/if}
    {/each}
  </div>
{/if}

<style>
  .quick-actions { display: flex; flex-wrap: wrap; gap: var(--space-group); }
  .quick-actions.touch-controls { display: grid; grid-auto-flow: column; grid-auto-columns: minmax(0, 1fr); padding: var(--space-group) var(--space-pane); }
  .quick-actions.touch-controls :global(.quick-action) { width: 100%; min-width: 0; }
  .quick-actions :global(.kit-menu__trigger.quick-action:not([aria-expanded="true"])) { background: color-mix(in srgb, var(--text-muted) 8%, var(--bg-raised, var(--bg-inset))); }
  @media (max-width: 640px) { .quick-actions.touch-controls { padding-inline: var(--page-gutter); } }
</style>
