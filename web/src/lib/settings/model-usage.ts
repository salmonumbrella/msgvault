// Sums and wording for the Model usage page. A null from the daemon means the
// value was never recorded, so it stays null here and is never shown as zero.
import type { ModelUsageRow } from '../api/generated/models';

const FEATURES: Readonly<Record<string, string>> = {
  profile_details: 'Profile details from messages',
  briefs: 'Briefs',
  promises: 'Promises in open loops',
  web_lookups: 'Web lookups',
  not_recorded: 'Not recorded by feature',
};

export function featureLabel(feature: string): string {
  return FEATURES[feature] ?? feature;
}

export interface UsageTotal {
  calls: number;
  input: number | null;
  output: number | null;
  cost: number | null;
  /** Some of the summed calls have a cost and others have none. */
  unpriced: boolean;
  failures: number | null;
  /** Some of the summed calls have a failure count and others have none. */
  uncounted: boolean;
}

export interface UsageGroup extends UsageTotal {
  key: string;
  day: string;
  feature: string;
  provider: string | null;
  model: string | null;
}

function add(sum: number | null, value: number | null): number | null {
  return value === null ? sum : (sum ?? 0) + value;
}

export function totalUsage(rows: readonly ModelUsageRow[]): UsageTotal {
  const total: UsageTotal = {
    calls: 0, input: null, output: null, cost: null, unpriced: false, failures: null, uncounted: false,
  };
  for (const row of rows) {
    total.calls += row.calls;
    total.input = add(total.input, row.input_tokens);
    total.output = add(total.output, row.output_tokens);
    total.cost = add(total.cost, row.cost_micro_usd);
    total.failures = add(total.failures, row.failures);
  }
  total.unpriced = total.cost !== null && rows.some(row => row.cost_micro_usd === null);
  total.uncounted = total.failures !== null && rows.some(row => row.failures === null);
  return total;
}

function groupBy(rows: readonly ModelUsageRow[], keyOf: (row: ModelUsageRow) => string): UsageGroup[] {
  const groups = new Map<string, ModelUsageRow[]>();
  for (const row of rows) {
    const key = keyOf(row);
    groups.set(key, [...(groups.get(key) ?? []), row]);
  }
  return [...groups].map(([key, members]) => {
    const { day, feature, provider, model } = members[0]!;
    return { key, day, feature, provider, model, ...totalUsage(members) };
  });
}

/** One line per feature, provider and model: highest cost first, unattributed usage last. */
export function usageByFeature(rows: readonly ModelUsageRow[]): UsageGroup[] {
  const unattributed = (group: UsageGroup) => Number(group.feature === 'not_recorded');
  return groupBy(rows, row => JSON.stringify([row.feature, row.provider, row.model])).sort((a, b) =>
    unattributed(a) - unattributed(b)
    || (b.cost ?? 0) - (a.cost ?? 0)
    || b.calls - a.calls
    || featureLabel(a.feature).localeCompare(featureLabel(b.feature)));
}

/** One line per UTC day, newest first. */
export function usageByDay(rows: readonly ModelUsageRow[]): UsageGroup[] {
  return groupBy(rows, row => row.day).sort((a, b) => b.day.localeCompare(a.day));
}

export function countText(value: number | null): string {
  return value === null ? 'Not recorded' : value.toLocaleString();
}

export function tokensText(input: number | null, output: number | null): string {
  return input === null && output === null ? 'Not recorded' : `${countText(input)} / ${countText(output)}`;
}

/** US dollars from millionths, with enough places that a small charge doesn't read as nothing. */
export function moneyText(microUSD: number | null): string {
  if (microUSD === null) return 'No cost recorded';
  const digits = microUSD >= 1_000_000 ? 2 : microUSD >= 100 ? 4 : 6;
  return new Intl.NumberFormat(undefined, {
    style: 'currency', currency: 'USD', minimumFractionDigits: 2, maximumFractionDigits: digits,
  }).format(microUSD / 1_000_000);
}

export function durationText(milliseconds: number | null): string {
  if (milliseconds === null) return '—';
  if (milliseconds < 1000) return `${milliseconds.toLocaleString()} ms`;
  return `${(milliseconds / 1000).toLocaleString(undefined, { maximumFractionDigits: 1 })} s`;
}
