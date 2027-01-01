import { fireEvent, render, screen, within } from '@testing-library/svelte';
import { describe, expect, it, vi } from 'vitest';

import '../../../test/english-locale.test-support';
import { createAPIClient } from '../../api/client';
import type { ModelUsageCall, ModelUsageReport, ModelUsageRow } from '../../api/generated/models';
import ModelUsageSettings from './ModelUsageSettings.svelte';

function row(values: Partial<ModelUsageRow>): ModelUsageRow {
  return {
    day: '2026-03-03', feature: 'profile_details', provider: 'Example Models', model: 'example-small', calls: 1,
    input_tokens: 100, output_tokens: 10, cost_micro_usd: 100_000, failures: 0, ...values,
  };
}

function call(values: Partial<ModelUsageCall>): ModelUsageCall {
  return {
    time: '2026-03-03T12:00:00Z', feature: 'profile_details', provider: 'Example Models', model: 'example-small',
    status: 'succeeded', input_tokens: 100, output_tokens: 10, cost_micro_usd: 100_000, latency_milliseconds: 1500,
    ...values,
  };
}

const lookup = {
  feature: 'web_lookups', provider: 'Example Lookup', model: null, input_tokens: null, output_tokens: null,
} as const;
const unrecorded = row({ feature: 'not_recorded', provider: null, model: null, calls: 4, input_tokens: 400, output_tokens: 40, cost_micro_usd: null, failures: null });
const report: ModelUsageReport = {
  since: '2026-02-02',
  rows: [
    row({ calls: 2, failures: 1 }),
    row({ day: '2026-03-02', calls: 3, input_tokens: 1000, output_tokens: 200, cost_micro_usd: 20_000 }),
    row({ ...lookup, calls: 5, cost_micro_usd: 500_000, failures: 2 }),
    unrecorded,
  ],
  recent: [
    call({}),
    call({ ...lookup, time: '2026-03-03T11:00:00Z', status: 'waiting', cost_micro_usd: null, latency_milliseconds: null }),
  ],
};

function open(...answers: (ModelUsageReport | Response | Promise<Response>)[]) {
  const asked: string[] = [];
  const fetchFn = vi.fn<typeof fetch>(async (input) => {
    asked.push(new URL((input as Request).url).search);
    const answer = answers[Math.min(asked.length, answers.length) - 1]!;
    return answer instanceof Response || answer instanceof Promise ? answer : Response.json(answer);
  });
  render(ModelUsageSettings, { client: createAPIClient(fetchFn) });
  return asked;
}

const total = (name: string) => screen.getByLabelText(name).textContent?.replace(/\s+/g, ' ').trim();
const cells = (table: string) => within(screen.getByRole('table', { name: table })).getAllByRole('row').slice(1)
  .map(line => within(line).getAllByRole('cell').map(cell => cell.textContent?.replace(/\s+/g, ' ').trim()));

describe('ModelUsageSettings', () => {
  it('adds up the period, by feature and by day, and lists recent calls', async () => {
    const asked = open(report);
    await screen.findByRole('table', { name: 'Usage by feature' });
    expect(asked).toEqual(['?days=30']);
    expect(total('Calls')).toBe('14');
    expect(total('Tokens (in / out)')).toBe('1,500 / 250');
    expect(total('Estimated cost')).toBe('$0.62 some calls have no cost recorded');
    expect(total('Failed calls')).toBe('3 some calls have no failure count recorded');
    expect(screen.getByText(/Your provider's bill is the real cost\./)).toBeDefined();

    expect(cells('Usage by feature')).toEqual([
      ['Web lookups', 'Example Lookup', '5', 'Not recorded', '$0.50', '2'],
      ['Profile details from messages', 'Example Modelsexample-small', '5', '1,100 / 210', '$0.12', '1'],
      ['Not recorded by feature', 'Not recorded', '4', '400 / 40', 'No cost recorded', 'Not recorded'],
    ]);
    expect(screen.getByText(/promise calls made before msgvault recorded each one, and calls for people since deleted or merged\./)).toBeDefined();
    expect(cells('Usage by day')).toEqual([
      ['Mar 3', '11', '500 / 50', '$0.60 some calls have no cost recorded', '3 some calls have no failure count recorded'],
      ['Mar 2', '3', '1,000 / 200', '$0.02', '0'],
    ].map(([day, ...rest]) => [expect.stringContaining(day!), ...rest]));

    const recent = cells('Recent calls');
    expect(recent[0]!.slice(1)).toEqual(['Profile details from messages', 'Example Modelsexample-small', 'Completed', '100 / 10', '$0.10', '1.5 s']);
    expect(recent[1]!.slice(1)).toEqual(['Web lookups', 'Example Lookup', 'Waiting', 'Not recorded', 'No cost recorded', '—']);
  });

  it('shows totals and the unrecorded line without recent calls', async () => {
    open({ since: '2026-02-02', rows: [unrecorded], recent: [] });
    await screen.findByRole('table', { name: 'Usage by feature' });
    expect(total('Calls')).toBe('4');
    expect(total('Estimated cost')).toBe('No cost recorded');
    expect(total('Failed calls')).toBe('Not recorded');
    expect(cells('Usage by feature')).toHaveLength(1);
    expect(screen.getByText(/promise calls made before msgvault recorded each one/)).toBeDefined();
    expect(screen.queryByRole('heading', { name: 'Recent calls' })).toBeNull();
  });

  it('says when the period has no calls, and loading while the next period loads', async () => {
    open({ since: '2026-02-02', rows: [], recent: [] }, new Promise<Response>(() => {}));
    expect(await screen.findByText('No model or lookup calls in this period.')).toBeDefined();
    expect(screen.queryByRole('table')).toBeNull();
    await fireEvent.click(screen.getByRole('radio', { name: '90 days' }));
    expect(screen.getByText('Loading…')).toBeDefined();
    expect(screen.queryByText('No model or lookup calls in this period.')).toBeNull();
  });

  it('offers Retry after a failed load', async () => {
    open(Response.json({ error: 'model_usage_failed' }, { status: 500 }), report);
    expect(await screen.findByText("Can't load model usage")).toBeDefined();
    await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    expect(await screen.findByRole('table', { name: 'Usage by feature' })).toBeDefined();
  });

  it('keeps the old numbers while a period loads and ignores a late answer for an earlier choice', async () => {
    let answerWeek!: (response: Response) => void;
    const week = new Promise<Response>(resolve => { answerWeek = resolve; });
    const asked = open(report, week, { since: '2025-12-04', rows: [row({ calls: 90 })], recent: [] });
    await screen.findByRole('table', { name: 'Usage by feature' });
    expect(screen.queryByRole('status')).toBeNull();
    await fireEvent.click(screen.getByRole('radio', { name: '7 days' }));
    expect(total('Calls')).toBe('14');
    expect(screen.getByRole('status').textContent).toBe('Loading…');
    await fireEvent.click(screen.getByRole('radio', { name: '90 days' }));
    await vi.waitFor(() => expect(total('Calls')).toBe('90'));
    expect(screen.queryByRole('status')).toBeNull();
    answerWeek(Response.json({ since: '2026-02-25', rows: [row({ calls: 7 })], recent: [] }));
    await new Promise(resolve => setTimeout(resolve));
    expect(total('Calls')).toBe('90');
    expect(asked).toEqual(['?days=30', '?days=7', '?days=90']);
  });
});
