import { vi } from 'vitest';

import { createAPIClient } from '../../api/client';
import type { DailyNoteEntry } from '../../api/generated/models';

export function entry(id: number, fields: Partial<DailyNoteEntry> = {}): DailyNoteEntry {
  return {
    id, local_date: '2026-10-13', ordinal: id, kind: 'note', body: `Entry ${id}`, author: 'user', source: 'user',
    person_ids: [7], files: [], created_at: '2026-10-13T10:00:00Z', updated_at: '2026-10-13T10:00:00Z', ...fields,
  };
}

export interface Call { method: string; path: string; query: Record<string, string>; body: unknown }

/** A client that records each request and answers it with `answer`. */
export function fakeClient(answer: (call: Call) => Response | Promise<Response> | undefined) {
  const calls: Call[] = [];
  const client = createAPIClient(vi.fn<typeof fetch>(async (input, init) => {
    const request = input instanceof Request ? input : new Request(new URL(String(input), 'http://localhost'), init);
    const url = new URL(request.url);
    const text = await request.text();
    const call = { method: request.method, path: url.pathname, query: Object.fromEntries(url.searchParams), body: text && request.headers.get('content-type')?.includes('application/json') ? JSON.parse(text) : undefined };
    calls.push(call);
    return answer(call) ?? Response.json({ error: 'internal_error', message: 'unexpected request' }, { status: 500 });
  }));
  return { client, calls };
}
