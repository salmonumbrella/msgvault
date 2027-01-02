import { createAPIClient } from '../../api/client';
import type { IdentityMatchCandidate } from '../../api/generated/models';
import { requestOf } from '../../directory/entity-fixtures.test-support';
import { emptyProfile } from '../../directory/profile-fixtures.test-support';
import { person } from '../../directory/person-fixtures.test-support';
import { DirectoryReviewController } from '../../directory/review-controller.svelte';
import { pair } from '../shell/fixtures.test-support';

type Tier = 'very_likely' | 'likely' | 'check_carefully';

export function savedPair(id: number, left: number, right: number, tier: Tier = 'check_carefully'): IdentityMatchCandidate {
  return {
    ...pair, id, left_kind: 'person', left_id: left, right_kind: 'person', right_id: right,
    actionable: false, blocker: 'person_merge_required', review_token: `review-${id}`,
    review: { tier, reason: 'Same name', cautions: [], left: { name: `Person ${left}`, detail: `p${left}@example.com` }, right: { name: `Person ${right}`, detail: `p${right}@example.com` } },
  };
}

export interface Archive {
  rows: IdentityMatchCandidate[];
  names?: Record<number, string>;
  emails?: Record<number, string[]>;
  failProfiles?: Set<number>;
  failIdentities?: Set<number>;
  failDecisions?: boolean;
  /** Decisions are answered once this resolves. */
  holdDecisions?: Promise<void>;
}

/** A controller over a made-up archive; every request it makes is recorded. */
export function duplicateArchive(archive: Archive) {
  const requests: Request[] = [];
  const controller = new DirectoryReviewController(createAPIClient(async input => {
    const request = requestOf(input);
    requests.push(request);
    const url = new URL(request.url), path = url.pathname;
    const id = Number(path.match(/\/(\d+)(?:\/|$)/)?.[1]);
    if (request.method === 'POST') {
      await archive.holdDecisions;
      if (archive.failDecisions) return Response.json({ error: 'unavailable', message: 'Decision unavailable. Try again.' }, { status: 503 });
      const row = archive.rows.find(row => row.id === id)!;
      archive.rows = archive.rows.filter(row => row.id !== id);
      return Response.json({ candidate: { ...row, state: 'rejected' }, cache_state: 'ready', identity_revision: 8 });
    }
    if (path.endsWith('/identity/match-candidates')) {
      const offset = Number(url.searchParams.get('offset')), states = url.searchParams.get('state')!.split(',');
      return Response.json({ candidates: archive.rows.filter(row => states.includes(row.state)).slice(offset, offset + 11), offset, limit: 11 });
    }
    if (path.includes('/participants/')) return Response.json({ id, display_label: `Sender ${id}`, activity_count: 3, last_at: '2026-07-01T00:00:00Z',
      identifiers: [{ participant_id: id, type: 'email', value: `sender${id}@example.com`, is_primary: true }] });
    const saved = person(id, 2, [id * 100], archive.names?.[id] ?? `Person ${id}`);
    if (path.endsWith('/identities')) {
      if (archive.failIdentities?.has(id)) return Response.json({ message: 'unavailable' }, { status: 503 });
      return Response.json({ identities: (archive.emails?.[id] ?? [`p${id}@example.com`]).map(value => ({ kind: 'email', value, supported: true })) });
    }
    if (archive.failProfiles?.has(id)) return Response.json({ message: 'unavailable' }, { status: 503 });
    return Response.json(emptyProfile(saved), { headers: { ETag: `"person-${id}-r2"` } });
  }));
  return { controller, requests, archive };
}
