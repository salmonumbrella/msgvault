<script lang="ts">
  import { Button, Chip, Disclosure, EmptyState, ScrollBox, SegmentedControl, Table, TableHeaderCell, type ChipTone } from '@kenn-io/kit-ui';
  import { onDestroy, onMount } from 'svelte';
  import { getSettingsModelUsage } from '../../api/generated/api/api';
  import type { ModelUsageReport } from '../../api/generated/models';
  import type { APIClient } from '../../api/client';
  import { browserTimeZone, civilDateLabel, clock, localDate } from '../../timeline/format';
  import {
    countText,
    durationText,
    featureLabel,
    moneyText,
    tokensText,
    totalUsage,
    usageByDay,
    usageByFeature,
    type UsageTotal,
  } from '../../settings/model-usage';

  let { client }: { client: APIClient } = $props();

  const PERIODS = [
    { value: '7', label: '7 days' },
    { value: '30', label: '30 days' },
    { value: '90', label: '90 days' },
  ];
  const STATUSES: Readonly<Record<string, { label: string; tone: ChipTone }>> = {
    succeeded: { label: 'Completed', tone: 'success' },
    failed: { label: 'Failed', tone: 'danger' },
    waiting: { label: 'Waiting', tone: 'info' },
    stopped: { label: 'Stopped', tone: 'muted' },
  };
  // "(in / out)" stays together when a narrow column wraps the header.
  const TOKENS = 'Tokens (in\u00a0/\u00a0out)';
  const timezone = browserTimeZone() || 'UTC';
  const year = String(new Date().getUTCFullYear());

  let days = $state('30');
  let report = $state<ModelUsageReport>();
  let loading = $state(true);
  let failed = $state(false);
  let request: AbortController | undefined;

  async function load(): Promise<void> {
    request?.abort();
    const controller = new AbortController();
    request = controller;
    loading = true;
    failed = false;
    try {
      const { data, response } = await getSettingsModelUsage({ days: Number(days) }, { ...client, signal: controller.signal });
      if (controller.signal.aborted) return;
      report = response.ok ? data : undefined;
      failed = !report;
    } catch {
      if (controller.signal.aborted) return;
      report = undefined;
      failed = true;
    }
    loading = false;
  }

  function choosePeriod(value: string): void {
    days = value;
    void load();
  }

  onMount(() => void load());
  onDestroy(() => request?.abort());

  const totals = $derived(totalUsage(report?.rows ?? []));
  const byFeature = $derived(usageByFeature(report?.rows ?? []));
  const byDay = $derived(usageByDay(report?.rows ?? []));
  const empty = $derived(!report?.rows.length && !report?.recent.length);
</script>

{#snippet cost(total: Pick<UsageTotal, 'cost' | 'unpriced'>)}
  {moneyText(total.cost)}{#if total.unpriced}{' '}<span class="sub">some calls have no cost recorded</span>{/if}
{/snippet}

{#snippet failures(total: Pick<UsageTotal, 'failures' | 'uncounted'>)}
  {countText(total.failures)}{#if total.uncounted}{' '}<span class="sub">some calls have no failure count recorded</span>{/if}
{/snippet}

{#snippet provider(name: string | null, model: string | null)}
  {name ?? 'Not recorded'}{#if model}<span class="sub">{model}</span>{/if}
{/snippet}

{#snippet amounts(total: UsageTotal)}
  <td class="number">{total.calls.toLocaleString()}</td>
  <td class="number">{tokensText(total.input, total.output)}</td>
  <td class="number cost">{@render cost(total)}</td>
  <td class="number">{@render failures(total)}</td>
{/snippet}

<div class="model-usage" aria-busy={loading}>
  <div class="period">
    <SegmentedControl ariaLabel="Period" options={PERIODS} value={days} onchange={choosePeriod} />
    <!-- The numbers below are for the earlier period until the new ones arrive. -->
    {#if loading && !empty}<p class="muted" role="status">Loading…</p>{/if}
  </div>

  {#if failed}
    <EmptyState title="Can't load model usage" role="status"><Button label="Retry" onclick={() => void load()} /></EmptyState>
  {:else if !report || (loading && empty)}
    <p class="muted" role="status">Loading…</p>
  {:else if empty}
    <EmptyState title="No model or lookup calls in this period." role="status" />
  {:else}
    <div class="summary">
      <dl class="totals">
        <div><dt>Calls</dt><dd aria-label="Calls">{totals.calls.toLocaleString()}</dd></div>
        <div><dt>Tokens (in / out)</dt><dd aria-label="Tokens (in / out)">{tokensText(totals.input, totals.output)}</dd></div>
        <div><dt>Estimated cost</dt><dd aria-label="Estimated cost">{@render cost(totals)}</dd></div>
        <div><dt>Failed calls</dt><dd aria-label="Failed calls">{@render failures(totals)}</dd></div>
      </dl>
      <p class="muted">Tokens and cost are estimates, usually on the high side. Your provider's bill is the real cost.</p>
    </div>

    <section aria-labelledby="model-usage-feature">
      <h3 id="model-usage-feature">By feature</h3>
      <ScrollBox class="usage-scroll" axis="x" label="Scrollable usage by feature">
        <Table aria-label="Usage by feature" class="usage-table" zebra={false} unsorted>
          {#snippet header()}
            <TableHeaderCell label="Feature" />
            <TableHeaderCell label="Provider and model" />
            <TableHeaderCell label="Calls" numeric />
            <TableHeaderCell label={TOKENS} numeric />
            <TableHeaderCell label="Cost" numeric />
            <TableHeaderCell label="Failed" numeric />
          {/snippet}
          {#each byFeature as group (group.key)}
            <tr>
              <td>{featureLabel(group.feature)}</td>
              <td>{@render provider(group.provider, group.model)}</td>
              {@render amounts(group)}
            </tr>
          {/each}
        </Table>
      </ScrollBox>
      <!-- Outside the table, so it wraps to the page and never widens a column. -->
      {#if byFeature.some(group => group.feature === 'not_recorded')}
        <p class="muted">Not recorded by feature: promise calls made before msgvault recorded each one, and calls for people since deleted or merged.</p>
      {/if}
    </section>

    <Disclosure variant="plain" title="By day" class="by-day">
      <ScrollBox class="usage-scroll" axis="x" label="Scrollable usage by day">
        <Table aria-label="Usage by day" class="usage-table" zebra={false} unsorted>
          {#snippet header()}
            <TableHeaderCell label="Day (UTC)" />
            <TableHeaderCell label="Calls" numeric />
            <TableHeaderCell label={TOKENS} numeric />
            <TableHeaderCell label="Cost" numeric />
            <TableHeaderCell label="Failed" numeric />
          {/snippet}
          {#each byDay as group (group.key)}
            <tr>
              <td>{civilDateLabel(group.day, year)}</td>
              {@render amounts(group)}
            </tr>
          {/each}
        </Table>
      </ScrollBox>
    </Disclosure>

    {#if report.recent.length > 0}
      <section aria-labelledby="model-usage-recent">
        <h3 id="model-usage-recent">Recent calls</h3>
        <ScrollBox class="usage-scroll" axis="x" label="Scrollable recent calls">
          <Table aria-label="Recent calls" class="usage-table" zebra={false} unsorted>
            {#snippet header()}
              <TableHeaderCell label="Time" />
              <TableHeaderCell label="Feature" />
              <TableHeaderCell label="Provider and model" />
              <TableHeaderCell label="Status" />
              <TableHeaderCell label={TOKENS} numeric />
              <TableHeaderCell label="Cost" numeric />
              <TableHeaderCell label="Duration" numeric />
            {/snippet}
            {#each report.recent as call, index (index)}
              {@const status = STATUSES[call.status] ?? { label: call.status, tone: 'neutral' as const }}
              <tr>
                <td class="nowrap"><time datetime={call.time}>{civilDateLabel(localDate(call.time, timezone), year)}<span class="sub">{clock(call.time, timezone)}</span></time></td>
                <td>{featureLabel(call.feature)}</td>
                <td>{@render provider(call.provider, call.model)}</td>
                <td><Chip size="sm" tone={status.tone} uppercase={false}>{status.label}</Chip></td>
                <td class="number">{tokensText(call.input_tokens, call.output_tokens)}</td>
                <td class="number cost">{moneyText(call.cost_micro_usd)}</td>
                <td class="number">{durationText(call.latency_milliseconds)}</td>
              </tr>
            {/each}
          </Table>
        </ScrollBox>
      </section>
    {/if}
  {/if}
</div>

<style>
  .model-usage {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--section-gap);
    min-width: 0;
  }
  section,
  .summary {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--field-gap);
    min-width: 0;
  }
  .period {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    justify-self: start;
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
  .muted {
    color: var(--text-muted);
    font-size: var(--type-meta-size);
    line-height: var(--type-meta-line);
  }
  .totals {
    display: grid;
    grid-template-columns: repeat(4, minmax(0, 1fr));
    gap: var(--space-3);
  }
  .totals > div {
    display: flex;
    flex-direction: column;
    gap: var(--space-2);
    min-width: 0;
    padding: var(--space-3) var(--space-4);
    border-left: 2px solid var(--border-strong);
    border-start-start-radius: 0;
    border-end-start-radius: 0;
    background: var(--bg-inset);
  }
  dt {
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }
  dd {
    color: var(--text-primary);
    font-size: var(--font-size-lg);
    font-weight: 600;
    font-variant-numeric: tabular-nums;
    overflow-wrap: anywhere;
  }
  .sub {
    display: block;
    color: var(--text-muted);
    font-size: var(--type-small-size);
    font-weight: normal;
    line-height: var(--type-small-line);
  }
  /* A long qualification wraps under its amount instead of widening the column. */
  td .sub {
    white-space: normal;
  }
  .model-usage :global(.by-day > .kit-disclosure__summary) {
    color: var(--text-secondary);
    font-size: var(--type-meta-size);
    line-height: var(--type-meta-line);
  }
  .model-usage :global(.by-day[open] > .kit-disclosure__summary) {
    margin-bottom: var(--field-gap);
  }
  /* The table keeps the same left edge as the others. */
  .model-usage :global(.by-day > .kit-disclosure__content) {
    padding-left: 0;
  }
  /* Each table scrolls sideways in its own box, so the page never does. */
  .model-usage :global(.kit-scrollbox.usage-scroll) {
    min-width: 0;
    border: 1px solid var(--border-muted);
    border-radius: var(--radius-md);
    /* Seven columns fit the settings card with slightly tighter cells. */
    --row-pad-inline: var(--space-3);
  }
  .model-usage :global(.usage-scroll .kit-scrollbox__viewport:focus-visible) {
    outline: var(--focus-ring);
    outline-offset: -2px;
  }
  .model-usage :global(.usage-scroll .kit-table-wrapper),
  .model-usage :global(.usage-scroll .kit-table-viewport) {
    flex: none;
    overflow: visible;
    border: 0;
  }
  /* Words wrap so every column fits the card; a phone keeps this width and scrolls. */
  .model-usage :global(.usage-table .kit-table) {
    min-width: 40rem;
  }
  .model-usage :global(.usage-table th) {
    white-space: normal;
    vertical-align: bottom;
  }
  .model-usage :global(.usage-table td) {
    vertical-align: top;
  }
  .model-usage :global(.usage-table tbody tr:last-child td) {
    border-bottom: 0;
  }
  .number {
    text-align: right;
    white-space: nowrap;
    font-variant-numeric: tabular-nums;
  }
  .nowrap {
    white-space: nowrap;
  }
  /* "No cost recorded" may wrap; an amount has no space to break at. */
  .number.cost {
    white-space: normal;
  }
  @media (max-width: 640px) {
    .model-usage :global(.usage-table .kit-table) {
      min-width: 50rem;
    }
    /* A cost note scrolled out of view must not make its row taller. */
    td .sub {
      white-space: nowrap;
    }
    .model-usage :global(.usage-table th) {
      white-space: nowrap;
    }
    .totals {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }
</style>
