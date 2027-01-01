<script lang="ts">
  import { Button, Chip, CopyCommand, EmptyState, Table, TableHeaderCell } from '@kenn-io/kit-ui';
  import { onDestroy, onMount } from 'svelte';
  import { getBackupStatus, startBackup } from '../../api/generated/api/api';
  import type { APIClient } from '../../api/client';
  import type { BackupStatusResponse } from '../../api/generated/models';
  import { backupCheckChip, backupSummary } from '../../settings/backups';
  import { formatBytes, formatShortDateTime } from '../../util/format';
  import InlineNotice from '../common/InlineNotice.svelte';

  let {
    client,
    saved,
  }: {
    client: APIClient;
    /** The backup settings in config.toml, which the daemon may not be using yet. */
    saved: { repo?: unknown; schedule?: unknown; keep?: unknown };
  } = $props();

  let status = $state<BackupStatusResponse>();
  let loadFailed = $state(false);
  let starting = $state(false);
  let startError = $state<string>();
  const controller = new AbortController();
  let timer: ReturnType<typeof setTimeout> | undefined;

  const summary = $derived(status && backupSummary(status));
  const stale = $derived(
    status !== undefined &&
      ((saved.schedule !== undefined && saved.schedule !== status.schedule) ||
        (saved.keep !== undefined && saved.keep !== status.keep) ||
        (saved.repo !== undefined && saved.repo !== status.repo)),
  );

  onMount(() => void load());
  onDestroy(() => {
    controller.abort();
    clearTimeout(timer);
  });

  // While a backup runs, ask again 5 s after each answer, so requests never overlap.
  async function load(): Promise<void> {
    clearTimeout(timer);
    try {
      const { data, response } = await getBackupStatus({ ...client, signal: controller.signal });
      if (controller.signal.aborted) return;
      loadFailed = !response.ok || !data;
      if (response.ok && data) status = data;
    } catch {
      if (controller.signal.aborted) return;
      loadFailed = true;
    }
    if (status?.running) timer = setTimeout(() => void load(), 5000);
  }

  function retry(): void {
    loadFailed = false;
    void load();
  }

  async function backUpNow(): Promise<void> {
    if (starting || !status) return;
    starting = true;
    startError = undefined;
    try {
      const { response, error } = await startBackup({ ...client, signal: controller.signal });
      if (!response.ok) throw new Error(error?.message);
      status = { ...status, running: true };
      await load();
    } catch (cause) {
      if (!controller.signal.aborted) startError = cause instanceof Error ? cause.message : '';
    } finally {
      starting = false;
    }
  }
</script>

{#if !status}
  {#if loadFailed}
    <EmptyState title="Can't load backups"><Button label="Retry" onclick={retry} /></EmptyState>
  {:else}
    <p class="muted" role="status">Loading…</p>
  {/if}
{:else if summary}
  <section class="block" aria-label="Status">
    <h3>Status</h3>
    {#if loadFailed}
      <InlineNotice message="Can't reach msgvault, so the backup status is unknown." actionLabel="Retry" onaction={retry} />
    {:else if summary.chip}
      <p class="summary" role="status">
        <Chip size="sm" tone={summary.chip.tone} dot uppercase={false}>{summary.chip.label}</Chip>
        {#if summary.text && !summary.notice}<span>{summary.text}</span>{/if}
      </p>
    {/if}
    {#if startError !== undefined}
      <InlineNotice message="Couldn't start a backup. msgvault may be restarting." details={startError} />
    {/if}
    {#if summary.notice && !loadFailed}
      <InlineNotice
        tone={summary.notice}
        message={summary.text}
        details={status.error}
        actionLabel={summary.unreadable ? 'Retry' : undefined}
        onaction={summary.unreadable ? retry : undefined}
      />
    {/if}
    {#if status.prune_failed && !status.running}
      <InlineNotice tone="warning" message="The backup passed its check, but older snapshots couldn't be removed." details={status.error} />
    {/if}

    {#if status.state === 'none'}
      {#if stale}
        <p class="text">Your saved backup settings apply after msgvault restarts.</p>
      {:else}
        <p class="text">
          No backup folder is set. Run <code>msgvault backup init --repo &lt;folder&gt;</code>, set <code>repo</code>
          under <code>[backup]</code> in config.toml, then restart msgvault.
        </p>
      {/if}
    {:else}
      <dl class="facts">
        <div>
          <dt>Newest snapshot</dt>
          <dd>
            {status.snapshots[0] ? formatShortDateTime(status.snapshots[0].created_at) : summary.unreadable ? 'Unknown' : 'None'}
          </dd>
        </div>
        <div>
          <dt>Next backup</dt>
          <dd>{status.next_run ? formatShortDateTime(status.next_run) : 'Not scheduled'}</dd>
        </div>
        <div>
          <dt>Backup folder</dt>
          <dd data-mono>{status.repo}</dd>
        </div>
      </dl>
      {#if stale}
        <p class="muted">Your saved backup settings apply after msgvault restarts.</p>
      {:else if !status.schedule}
        <div class="command">
          <p class="muted">Set a schedule to use Back up now. You can run this any time:</p>
          <CopyCommand command="msgvault backup create" />
        </div>
      {/if}
      {#if status.schedule}
        <div class="action">
          <Button
            label="Back up now"
            tone="info"
            surface="solid"
            disabled={starting || status.running}
            focusableWhenDisabled
            onclick={() => void backUpNow()}
          />
          {#if status.keep > 0}
            <p class="muted">Keeps the newest {status.keep} snapshots and any they need to restore. Removes the rest, including ones you took yourself.</p>
          {/if}
        </div>
      {/if}
    {/if}
  </section>

  {#if status.state !== 'none' && !summary.unreadable}
    <section class="block" aria-label="Snapshots">
      <h3>Snapshots</h3>
      {#if status.snapshots.length === 0}
        <p class="muted">No snapshots yet.</p>
      {:else}
        <Table aria-label="Snapshots" zebra={false} class="snapshot-table" unsorted>
          {#snippet header()}
            <TableHeaderCell label="Taken" />
            <TableHeaderCell label="Check" />
            <TableHeaderCell label="Messages" />
            <TableHeaderCell label="Added" />
            <TableHeaderCell label="Tag" />
          {/snippet}
          {#each status.snapshots as snapshot (snapshot.snapshot_id)}
            {@const chip = backupCheckChip(snapshot.check)}
            <tr>
              <td>{formatShortDateTime(snapshot.created_at)}</td>
              <td><Chip size="sm" tone={chip.tone} dot uppercase={false}>{chip.label}</Chip></td>
              <td>{snapshot.messages.toLocaleString()}</td>
              <td>{formatBytes(snapshot.bytes_added)}</td>
              <td>{snapshot.tag ?? ''}</td>
            </tr>
          {/each}
        </Table>
      {/if}
      <p class="muted">Keep a copy off-site too. When no backup is running, sync the folder with rclone or a cloud drive.</p>
    </section>
  {/if}
{/if}

<style>
  .block {
    display: grid;
    gap: var(--space-5);
    min-width: 0;
  }
  h3,
  p,
  dl,
  dd {
    margin: 0;
  }
  h3 {
    font-size: var(--type-heading-size);
    line-height: var(--type-heading-line);
    font-weight: var(--font-weight-semibold);
  }
  .summary {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--control-gap);
  }
  .summary,
  .text {
    font-size: var(--type-body-size);
    line-height: var(--type-body-line);
  }
  .muted {
    color: var(--text-muted);
    font-size: var(--type-meta-size);
    line-height: var(--type-meta-line);
  }
  code {
    font-family: var(--font-mono);
    overflow-wrap: anywhere;
  }
  /* Label | value rows on the one label column, like Set in config.toml. */
  .facts {
    display: grid;
    gap: var(--field-gap);
  }
  .facts div {
    display: grid;
    grid-template-columns: var(--detail-label-width) minmax(0, 1fr);
    align-items: baseline;
    gap: var(--space-group);
  }
  dt {
    color: var(--text-secondary);
    font-size: var(--type-meta-size);
    line-height: var(--type-meta-line);
  }
  dd {
    color: var(--text-primary);
    font-size: var(--type-body-size);
    line-height: var(--type-body-line);
    overflow-wrap: anywhere;
  }
  .command {
    display: grid;
    justify-items: start;
    gap: var(--control-gap);
    min-width: 0;
  }
  .action {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--control-gap);
  }
  /* A bounded height, so a long history scrolls in place under its header. */
  .block :global(.kit-table-wrapper.snapshot-table) {
    flex: none;
    max-height: 20rem;
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-md);
  }
  .block :global(.snapshot-table .kit-table) {
    background: var(--bg-surface);
  }
  .block :global(.snapshot-table tbody td),
  .block :global(.snapshot-table thead th) {
    padding-inline: var(--pane-pad-x);
    vertical-align: middle;
    white-space: nowrap;
  }
  @media (max-width: 760px) {
    .action > :global(.kit-button) {
      flex: 1 0 100%;
    }
  }
</style>
