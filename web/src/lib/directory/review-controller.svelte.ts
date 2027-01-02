import { ENDPOINT_NAMES, endpointKey, groupByTier, savedID, suggestKeeper, tierOf, type ComparisonSide, type SavedSide, type EndpointSummary } from '../people/duplicates';
import {
  getParticipant as generatedGetParticipant,
  getPersonStructuredProfile, listPersonIdentities,
  reviewAcceptIdentityMatchCandidate as generatedAcceptIdentityMatchCandidate,
  listIdentityMatchCandidates as generatedListIdentityMatchCandidates,
  reviewRejectIdentityMatchCandidate as generatedRejectIdentityMatchCandidate,
} from '../api/generated/api/api';
import { createBrowserRequestID } from '../api/request-id';
import { SvelteMap, SvelteSet } from 'svelte/reactivity';
import type { APIClient } from '../api/client';
import type { IdentityMatchCandidate as GeneratedIdentityMatchCandidate } from '../api/generated/models';
import type { IdentityReviewState } from '../explore/models';
import { isMatchingPersonRevisionETag, mergeSavedPeople, personName, type PersonMergeSuccess } from './person-merge';
import type { PersonMergeProfile } from '../api/generated/models';
export const IDENTITY_REVIEW_PAGE_LIMIT = 10;
export type IdentityMatchCandidate = GeneratedIdentityMatchCandidate;
type Pending = {
  candidate: IdentityMatchCandidate;
  decision: 'accept' | 'reject';
  context: DirectoryReviewContextSnapshot;
  notes: string;
  merge?: { survivor: PersonMergeProfile; absorbed: PersonMergeProfile; key: string };
};
const changedPair = 'That pair changed, so your decision was not saved.';
type ReviewCommit = (patch: {
  identityState?: IdentityReviewState;
}) => void;
export type IdentityDecisionResult =
  | {
      ok: true;
      candidate: IdentityMatchCandidate;
      cacheState: 'ready' | 'stale';
      identityRevision: number;
      merge?: PersonMergeSuccess;
    }
  | {
      ok: false;
      kind: 'error' | 'stale';
      status: number;
      message: string;
    };
interface ReviewURLState {
  identityState: IdentityReviewState;
}
export interface DirectoryReviewContextSnapshot extends ReviewURLState {
  generation: number;
  offset: number;
}
/**
 * Browser-independent owner for the Directory review queue. URL filters stay
 * with ExploreState; request generations, offsets, pending decisions and
 * recovery state deliberately remain ephemeral.
 */
export class DirectoryReviewController {
  identityState = $state<IdentityReviewState>('candidate');
  rows = $state<IdentityMatchCandidate[]>([]);
  offset = $state(0);
  private moreRows = $state(false);
  loading = $state(false);
  error = $state<string | null>(null);
  pageError = $state<string | null>(null);
  decisionError = $state<string | null>(null);
  status = $state<string | null>(null);
  selected = $state<IdentityMatchCandidate>();
  private profiles = $state<Partial<Record<'left' | 'right', SavedSide | 'failed'>>>({});
  private comparisonAbort?: AbortController;
  private readonly keeperChoices = new SvelteMap<number, number>();
  armed = $state(false);
  /** Asks the view to move focus; a new object each time. */
  focus = $state<{ on: 'heading' | 'merge' }>();
  private wide = false;
  readonly summaries = new SvelteMap<string, EndpointSummary | 'failed'>();
  readonly hidden = new SvelteSet<number>();
  private lookupQueue: string[] = [];
  private lookupRunning = false;
  private lookupAbort = new AbortController();
  private lookupPauseMs = 120;
  private lookupTimer: ReturnType<typeof setTimeout> | undefined;
  private readonly onSettled: (result: IdentityDecisionResult) => void | Promise<void>;
  private settlement: Promise<IdentityDecisionResult | undefined> | undefined;
  pending = $state<Pending>();
  readonly pendingDecisions = new SvelteSet<number>();
  private readonly client: APIClient;
  private readonly commit: ReviewCommit;
  private pageAbort: AbortController | undefined;
  private pageGeneration = 0;
  private reviewContextGeneration = $state(0);
  private retryOffset: number | undefined;
  private initialized = false;
  private disposed = false;
  private readonly decisionRequests = new Map<number, AbortController>();
  private readonly decisionDrafts = new SvelteMap<number, string>();
  constructor(client: APIClient, commit: ReviewCommit = () => undefined, onSettled: (result: IdentityDecisionResult) => void | Promise<void> = () => undefined) {
    this.client = client;
    this.onSettled = onSettled;
    this.commit = commit;
  }
  get hasPreviousPage(): boolean {
    return this.offset > 0;
  }
  get hasNextPage(): boolean {
    return this.moreRows;
  }
  get history(): boolean {
    return this.identityState === 'accepted' || this.identityState === 'rejected';
  }
  /** The list's sections; History is one section without a level. */
  get groups() {
    const rows = this.rows.filter(row => !this.hidden.has(row.id));
    return this.history ? [{ tier: undefined, rows }] : groupByTier(rows);
  }
  /** Rows in the order the list shows them. */
  get shown(): IdentityMatchCandidate[] {
    return this.groups.flatMap(group => group.rows);
  }
  /** Beside the list a pair is always open; in one column, after Back, only a chosen one. */
  setWide(wide: boolean): void {
    this.wide = wide;
    if (wide && !this.selected) void this.openPair(this.shown[0]);
  }
  move(delta: 1 | -1): void {
    const rows = this.shown;
    const at = rows.findIndex(row => row.id === this.selected?.id);
    const next = at < 0 ? (delta > 0 ? rows[0] : rows.at(-1)) : rows[at + delta];
    if (next) void this.openPair(next);
  }
  isDecisionPending(candidateID: number): boolean {
    return this.pendingDecisions.has(candidateID);
  }
  getDecisionDraft(candidateID: number): string {
    return this.decisionDrafts.get(candidateID) ?? '';
  }
  setDecisionDraft(candidateID: number, draft: string): void {
    if (this.disposed || this.pendingDecisions.has(candidateID)) return;
    if (draft === '') this.decisionDrafts.delete(candidateID);
    else this.decisionDrafts.set(candidateID, draft);
  }
  reviewContextSnapshot(): DirectoryReviewContextSnapshot {
    return {
      generation: this.reviewContextGeneration,
      identityState: this.identityState,
      offset: this.offset,
    };
  }
  isReviewContextCurrent(context: DirectoryReviewContextSnapshot): boolean {
    return (
      !this.disposed &&
      context.generation === this.reviewContextGeneration &&
      context.identityState === this.identityState &&
      context.offset === this.offset
    );
  }
  applyURLState(state: ReviewURLState, historyRestoration = false): void {
    const unchanged = this.initialized && this.identityState === state.identityState;
    if (this.disposed || (unchanged && !historyRestoration)) return;
    this.initialized = true;
    if (historyRestoration) this.invalidateSummaries();
    this.resetIdentityContext(state.identityState);
    // Arriving opens the first pair, even where it covers the list.
    void this.loadIdentityPage(0, state.identityState, 'first');
  }
  async setIdentityState(identityState: IdentityReviewState): Promise<void> {
    if (this.identityState === identityState && this.initialized) return;
    const generation = this.reviewContextGeneration;
    const result = this.pending ? await this.settleDecision() : undefined;
    if (generation !== this.reviewContextGeneration || (result?.ok === false && result.kind === 'stale')) return;
    this.commit({ identityState });
    this.resetIdentityContext(identityState);
    if (result && !result.ok) this.decisionError = result.message;
    void this.loadIdentityPage(0, identityState);
  }
  async loadIdentityPage(
    targetOffset = this.offset,
    state: IdentityReviewState = this.identityState,
    land?: 'first' | number,
  ): Promise<boolean> {
    if (this.disposed) return false;
    const contextChanged = this.identityState !== state;
    if (contextChanged) {
      this.resetIdentityContext(state);
      targetOffset = 0;
    }
    this.initialized = true;
    this.identityState = state;
    this.pageAbort?.abort();
    const abort = new AbortController();
    this.pageAbort = abort;
    const generation = ++this.pageGeneration;
    this.loading = true;
    this.error = null;
    this.pageError = null;
    this.retryOffset = undefined;
    try {
      const response = await generatedListIdentityMatchCandidates(
        { state: state === 'accepted' || state === 'rejected' ? 'accepted,rejected' : 'candidate,conflict', limit: IDENTITY_REVIEW_PAGE_LIMIT + 1, offset: targetOffset },
        {
          ...this.client,
          signal: abort.signal,
        },
      );
      if (!this.ownsPage(abort, generation)) return false;
      if (response.data) {
        if (targetOffset > 0 && !response.data.candidates?.length) return await this.loadIdentityPage(0, state, land);
        const previous = this.shown;
        this.moreRows = (response.data.candidates?.length ?? 0) > IDENTITY_REVIEW_PAGE_LIMIT;
        this.rows = (response.data.candidates ?? []).slice(0, IDENTITY_REVIEW_PAGE_LIMIT);
        this.offset = response.data.offset;
        const row = this.pairAfterReload(previous, land);
        if (row?.id !== this.selected?.id || row?.review_token !== this.selected?.review_token) void this.openPair(row);
        else this.selected = row;
        return true;
      }
      this.retainPageFailure(targetOffset, failureMessage(response.error, response.response.status));
      return false;
    } catch (cause: unknown) {
      if (!this.ownsPage(abort, generation)) return false;
      this.retainPageFailure(targetOffset, failureMessage(cause, 0));
      return false;
    } finally {
      if (generation === this.pageGeneration) this.loading = false;
    }
  }
  private pairAfterReload(previous: IdentityMatchCandidate[], land?: 'first' | number) {
    const wanted = land ?? this.selected?.id;
    const current = this.rows.find(row => row.id === wanted);
    if (current || (!land && !this.wide)) return current;
    const shown = this.shown;
    const at = previous.findIndex(row => row.id === wanted);
    if (at < 0) return shown[0];
    const survivors = new Map(shown.map(row => [row.id, row]));
    const neighbors = [...previous.slice(at + 1), ...previous.slice(0, at).reverse()];
    return neighbors.map(row => survivors.get(row.id)).find(Boolean) ?? shown[0];
  }
  async loadNextPage(): Promise<void> {
    if (this.loading || !this.hasNextPage) return;
    await this.loadPageAfterSettlement(this.offset + this.rows.length);
  }
  async loadPreviousPage(): Promise<void> {
    if (this.loading || !this.hasPreviousPage) return;
    await this.loadPageAfterSettlement(Math.max(0, this.offset - IDENTITY_REVIEW_PAGE_LIMIT));
  }
  async retryPage(targetOffset = this.retryOffset ?? this.offset): Promise<void> {
    await this.loadPageAfterSettlement(targetOffset);
  }
  /** A page move made before a decision settles yields to any newer review context. */
  private async loadPageAfterSettlement(targetOffset: number): Promise<void> {
    const context = this.reviewContextSnapshot(), before = this.rows;
    const result = await this.settleDecision();
    if (!this.isReviewContextCurrent(context) || (result?.ok === false && result.kind === 'stale')) return;
    if (result?.ok && targetOffset > this.offset) {
      // A failed reload drops related pairs locally, but the server may still list them.
      targetOffset -= this.pageError || this.error ? 1 : before.filter(old => !this.rows.some(row => row.id === old.id)).length;
    }
    await this.loadIdentityPage(targetOffset);
  }
  side(which: 'left' | 'right'): ComparisonSide {
    if (!this.selected) return;
    return savedID(this.selected, which) ? this.profiles[which] : this.summaries.get(endpointKey(this.selected, which));
  }
  async openPair(row?: IdentityMatchCandidate): Promise<void> {
    this.comparisonAbort?.abort();
    this.selected = row;
    this.profiles = {};
    this.armed = false;
    if (!row || this.disposed) return;
    this.prioritizeSenders(row);
    this.comparisonAbort = new AbortController();
    const options = { ...this.client, signal: this.comparisonAbort.signal };
    await Promise.all((['left', 'right'] as const).map(async side => {
      const id = savedID(row, side);
      if (!id || (side === 'right' && id === savedID(row, 'left'))) return;
      const [profile, links] = await Promise.all([
        getPersonStructuredProfile({ id }, options).catch(() => undefined),
        listPersonIdentities({ id }, options).catch(() => undefined),
      ]);
      if (options.signal.aborted) return;
      const data = profile?.data, etag = profile?.response.headers.get('ETag');
      this.profiles[side] = links?.data && data?.person?.id === id && isMatchingPersonRevisionETag(etag, data.person)
        ? { ...data, etag, identities: links.data.identities ?? [] } : 'failed';
      if (side === 'left' && id === savedID(row, 'right')) this.profiles.right = this.profiles.left;
    }));
  }
  chooseKeeper(id: number): void {
    if (this.selected) this.keeperChoices.set(this.selected.id, id);
    this.armed = false;
  }
  get keeperID() { return this.merge?.survivor.person.id; }
  get merge() {
    const { left, right } = this.profiles;
    if (this.selected?.blocker !== 'person_merge_required' || !left || left === 'failed' || !right || right === 'failed') return;
    const choice = this.keeperChoices.get(this.selected.id);
    const keeper = choice === left.person.id || choice === right.person.id ? choice : suggestKeeper(left, right);
    return keeper === left.person.id ? { survivor: left, absorbed: right } : { survivor: right, absorbed: left };
  }
  get canSeparate(): boolean {
    const row = this.selected;
    return !!row?.review_token && !this.submitting && !this.hidden.has(row.id) && ['candidate', 'conflict'].includes(row.state);
  }
  get canMerge(): boolean {
    const row = this.selected;
    if (!row || !this.canSeparate) return false;
    if (row.blocker === 'person_merge_required') return !!this.merge;
    return row.actionable && [this.side('left'), this.side('right')].every(side => side && side !== 'failed');
  }
  get submitting(): boolean { return this.loading || this.pendingDecisions.size > 0; }
  /** The merge key. On Check carefully the first press only arms it. */
  pressMerge(): void {
    const row = this.selected;
    if (!row || !this.canMerge) return;
    if (tierOf(row) === 'check_carefully' && !this.armed) {
      this.armed = true;
      this.focus = { on: 'merge' };
    } else void this.queueDecision(row, 'accept');
  }
  pressSeparate(): void {
    if (this.selected && this.canSeparate) void this.queueDecision(this.selected, 'reject');
  }
  async queueDecision(candidate: IdentityMatchCandidate, decision: 'accept' | 'reject'): Promise<void> {
    const context = this.reviewContextSnapshot();
    const queued: Pending = { candidate: { ...candidate }, decision, context, notes: this.getDecisionDraft(candidate.id) };
    if (decision === 'accept' && candidate.blocker === 'person_merge_required') {
      const merge = this.merge;
      if (!merge || this.selected?.id !== candidate.id || this.selected.review_token !== candidate.review_token) return;
      this.chooseKeeper(merge.survivor.person.id);
      const snapshot = ({ person, etag }: PersonMergeProfile) => ({ person: { ...person }, etag });
      queued.merge = { survivor: snapshot(merge.survivor), absorbed: snapshot(merge.absorbed), key: createBrowserRequestID() };
    }
    if (this.pending || this.settlement) await this.settleDecision();
    if (!this.isReviewContextCurrent(context) || this.submitting || this.pending) return;
    const current = this.rows.find(row => row.id === candidate.id);
    if (!current || current.review_token !== queued.candidate.review_token) {
      this.decisionError = changedPair;
      return;
    }
    this.armed = false;
    const order = this.shown;
    const at = order.findIndex(row => row.id === candidate.id);
    this.hidden.add(candidate.id);
    this.pending = queued;
    if (this.selected?.id === candidate.id) {
      void this.openPair(order[at + 1] ?? order[at - 1]);
      this.focus = { on: 'heading' };
    }
  }
  undoDecision(): void {
    if (!this.pending) return;
    const { candidate } = this.pending;
    this.hidden.delete(candidate.id);
    this.pending = undefined;
    void this.openPair(this.rows.find(row => row.id === candidate.id));
    this.focus = { on: 'heading' };
  }
  settleDecision(): Promise<IdentityDecisionResult | undefined> {
    if (this.settlement) return this.settlement;
    const pending = this.pending;
    if (!pending) return Promise.resolve(undefined);
    this.pending = undefined;
    this.settlement = this.decideIdentity(pending).finally(() => { this.settlement = undefined; });
    return this.settlement;
  }
  async invalidate(active: boolean): Promise<void> {
    this.invalidateSummaries();
    this.resetIdentityContext(this.identityState);
    this.initialized = false;
    if (active) await this.settleDecision().then(() => this.loadIdentityPage(0));
  }

  retrySummary(key: string): void { this.summaries.delete(key); this.requestSummaries(); }
  /** Summaries describe whole clusters, so any identity change outdates them all. */
  private invalidateSummaries(): void { this.summaries.clear(); this.lookupAbort.abort(); }
  refreshSummaries(active: boolean): void {
    this.invalidateSummaries();
    if (active) this.requestSummaries();
  }
  /** Queues the lookups for the cards on the current page. */
  requestSummaries(): void {
    this.lookupQueue = [];
    this.lookupAbort.abort();
    this.lookupAbort = new AbortController();
    for (const candidate of this.rows) {
      for (const side of ['left', 'right'] as const) {
        const key = endpointKey(candidate, side);
        const kind = candidate[`${side}_kind`], id = candidate[`${side}_id`];
        if (kind === 'person') {
          const label = candidate.review?.[side];
          this.summaries.set(key, { id, name: label?.name || `Person ${id}`, address: label?.detail || 'Saved person', lastAt: null });
        } else if (kind !== 'participant') {
          this.summaries.set(key, { id, name: ENDPOINT_NAMES[kind] ?? 'Unknown', address: candidate.normalized_value ?? '', lastAt: null });
        } else if (!this.summaries.has(key) && !this.lookupQueue.includes(key)) this.lookupQueue.push(key);
      }
    }
    if (this.selected) this.prioritizeSenders(this.selected);
    this.pumpLookups();
  }

  private prioritizeSenders(row: IdentityMatchCandidate): void {
    for (const side of ['right', 'left'] as const) {
      const key = endpointKey(row, side);
      const index = this.lookupQueue.indexOf(key);
      if (index > 0) this.lookupQueue.unshift(...this.lookupQueue.splice(index, 1));
    }
  }

  private pumpLookups(): void {
    if (this.lookupRunning || this.lookupQueue.length === 0 || this.disposed) return;
    const key = this.lookupQueue.shift()!;
    this.lookupRunning = true;
    void this.lookup(key).finally(() => {
      this.lookupTimer = setTimeout(() => {
        this.lookupRunning = false;
        this.pumpLookups();
      }, this.lookupPauseMs);
    });
  }

  private async lookup(key: string, signal = this.lookupAbort.signal): Promise<void> {
    const id = Number(key.split(':')[1]);
    try {
      const response = await generatedGetParticipant({ id }, undefined, { ...this.client, signal });
      if (this.disposed || signal.aborted) return;
      const person = response.data;
      if (!person) {
        this.summaries.set(key, 'failed');
        return;
      }
      const identifiers = person.identifiers?.filter(identifier => identifier.participant_id === id);
      const primary = identifiers?.find(identifier => identifier.is_primary) ?? identifiers?.[0];
      const member = person.cluster?.members?.find(member => member.participant_id === id);
      this.summaries.set(key, {
        id,
        name: primary?.participant_display_name || member?.display_name || (person.id === id ? person.display_label : '') || primary?.display_value || primary?.value || `Person ${id}`,
        address: primary?.value || member?.email || member?.phone || '',
        lastAt: person.last_at ?? null,
        identifiers,
        count: person.activity_count ?? 0,
      });
    } catch {
      if (!this.disposed && !signal.aborted) this.summaries.set(key, 'failed');
    }
  }

  destroy(): void {
    this.disposed = true;
    this.comparisonAbort?.abort();
    this.lookupAbort.abort();
    clearTimeout(this.lookupTimer);
    this.pageAbort?.abort();
    this.pageAbort = undefined;
    ++this.pageGeneration;
    for (const request of this.decisionRequests.values()) request.abort();
    this.decisionRequests.clear();
    this.pendingDecisions.clear();
    this.decisionDrafts.clear();
    this.loading = false;
  }

  private async refreshChangedPair(id: number, context: Pending['context']) {
    this.invalidateSummaries();
    if (this.isReviewContextCurrent(context)) void this.openPair();
    await this.loadIdentityPage(this.offset, this.identityState, id);
    if (this.selected?.id === id) this.focus = { on: 'heading' };
  }

  private async decideIdentity({ candidate, decision, notes, context, merge }: Pending): Promise<IdentityDecisionResult> {
    const { id, review_token } = candidate;
    const abort = new AbortController();
    this.decisionRequests.set(id, abort);
    this.pendingDecisions.add(id);
    this.decisionError = this.status = null;
    const options = { signal: abort.signal, keepalive: true };
    let result: IdentityDecisionResult | undefined;
    try {
      if (!review_token) return result = { ok: false, kind: 'error', status: 0, message: 'Refresh the review before deciding.' };
      const decide = decision === 'accept' ? generatedAcceptIdentityMatchCandidate : generatedRejectIdentityMatchCandidate;
      const check = await decide({ id }, { review_token, notes: notes.trim() || undefined }, { ...this.client, ...options });
      const response = merge && check.error?.error === 'person_merge_required'
        ? await mergeSavedPeople(this.client, merge.survivor, merge.absorbed, merge.key, options)
        : check;
      if (!this.ownsDecision(id, abort)) return { ok: false, kind: 'error', status: 0, message: 'Decision was superseded.' };
      if ('message' in response || ('response' in response && !response.data)) {
        const saved = 'message' in response;
        const status = saved ? response.status : response.response.status;
        const stale = status === 404 || (saved ? response.stale : ['identity_match_review_stale', 'person_merge_required'].includes(response.error?.error ?? ''));
        if (!stale) {
          await this.loadIdentityPage();
          return result = { ok: false, kind: 'error', status, message: saved ? response.message : failureMessage(response.error, status) };
        }
        await this.refreshChangedPair(id, context);
        const message = saved ? 'One of these people changed, so nothing was merged.' : changedPair;
        return result = { ok: false, kind: 'stale', status, message };
      }
      if (decision === 'accept') this.invalidateSummaries();
      const success = 'result' in response ? response : undefined;
      const data = 'result' in response ? response.result : response.data!;
      const decided = 'result' in response ? candidate : response.data!.candidate;
      this.decisionDrafts.delete(id);
      this.keeperChoices.delete(id);
      if (this.isReviewContextCurrent(context)) {
        this.rows = this.rows.filter(row => row.id !== id);
        if (success) this.status = `Profiles merged into ${personName(success.survivor)}.`;
        else this.status = decided.state === 'rejected' ? 'Kept separate.' : decided.application_pending ? 'Merge pending.' : 'Merged.';
      }
      result = { ok: true, candidate: decided, cacheState: data.cache_state, identityRevision: data.identity_revision, merge: success };
      await Promise.resolve().then(() => this.onSettled(result!)).catch(() => undefined);
      const refreshed = await this.loadIdentityPage();
      if (refreshed && success && this.isReviewContextCurrent(context) && this.rows.some(row => row.id === id)) this.status += ' The pair you merged is back in the list: open it and choose Merge again to record the sender match.';
      if (!refreshed && success && this.pageError && this.isReviewContextCurrent(context)) {
        const affected = new Set<number | undefined>([success.survivor.id, success.result.merge.absorbed_person_id]);
        this.rows = this.rows.filter(row => !affected.has(savedID(row, 'left')) && !affected.has(savedID(row, 'right')));
        if (this.selected && !this.rows.some(row => row.id === this.selected?.id)) void this.openPair();
      }
      return result;
    } catch (cause: unknown) {
      return result = { ok: false, kind: 'error', status: 0, message: failureMessage(cause, 0) };
    } finally {
      if (this.ownsDecision(id, abort)) {
        this.decisionRequests.delete(id);
        this.pendingDecisions.delete(id);
        this.hidden.delete(id);
        if (result && !result.ok) {
          this.decisionError = result.message;
          await this.onSettled(result);
        }
      }
    }
  }
  private ownsPage(abort: AbortController, generation: number): boolean {
    return !this.disposed && !abort.signal.aborted && this.pageAbort === abort && this.pageGeneration === generation;
  }
  private ownsDecision(candidateID: number, abort: AbortController): boolean {
    return !this.disposed && !abort.signal.aborted && this.decisionRequests.get(candidateID) === abort;
  }
  private retainPageFailure(targetOffset: number, message: string): void {
    this.retryOffset = targetOffset;
    this[this.rows.length > 0 ? 'pageError' : 'error'] = message;
    this.requestSummaries();
  }
  private resetIdentityContext(identityState: IdentityReviewState): void {
    ++this.reviewContextGeneration;
    this.pageAbort?.abort();
    this.pageAbort = undefined;
    ++this.pageGeneration;
    this.identityState = identityState;
    this.rows = [];
    this.moreRows = false;
    this.lookupQueue = [];
    this.offset = 0;
    this.loading = false;
    this.error = null;
    this.pageError = null;
    this.decisionError = null;
    this.status = null;
    void this.openPair();
    this.retryOffset = undefined;
  }
}
function failureMessage(error: unknown, status: number): string {
  if (typeof error === 'object' && error !== null && 'message' in error && typeof error.message === 'string') {
    return error.message;
  }
  if (error instanceof Error && error.message) return error.message;
  return status > 0 ? `Request failed (${status}).` : 'Request failed.';
}
