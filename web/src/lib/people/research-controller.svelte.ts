import { SvelteSet } from 'svelte/reactivity';
import type { APIClient } from '../api/client';
import {
  getPersonResearch, savePersonResearchLink, setPersonTracking, startPersonResearch, takeBackPersonResearch,
} from '../api/generated/api/api';
import type { Citation, PersonContactPoint, PersonResearchResponse, PersonResearchTakeBack } from '../api/generated/models';
import type { APIResponse } from '../api/runtime';

type Link = Pick<Citation, 'id' | 'canonical_url'>;

// The card shows server errors as sentences, and most arrive without a period.
const sentence = (message: string) => /[.!?]$/.test(message) ? message : `${message}.`;

export class ResearchController {
  data = $state.raw<PersonResearchResponse>();
  loading = $state(false);
  pending = $state(false);
  error = $state<string>();
  actionError = $state<string>();
  needsTracking = $state<string>();
  takeBackResult = $state.raw<PersonResearchTakeBack>();
  private limit = $state(20);
  private personID?: number;
  private request?: AbortController;
  private reading?: Promise<void>;
  private timer?: ReturnType<typeof setTimeout>;
  private retry?: { fingerprint: string; key: string };
  private saved = new SvelteSet<string>();

  constructor(private client: APIClient, private onChanged: () => void) {}

  get hasMore(): boolean {
    return this.limit < 200 && this.data?.attempts.length === this.limit;
  }

  async setPerson(id: number): Promise<void> {
    if (id !== this.personID) {
      this.destroy();
      this.personID = id;
      this.data = undefined;
      this.limit = 20;
      this.retry = undefined;
      this.needsTracking = undefined;
      this.error = undefined;
      this.actionError = undefined;
      this.takeBackResult = undefined;
      this.saved.clear();
    }
    await this.refresh();
  }

  destroy(): void {
    this.request?.abort();
    clearTimeout(this.timer);
    this.personID = undefined;
    this.pending = false;
    this.loading = false;
  }

  private begin(): AbortSignal {
    this.request?.abort();
    clearTimeout(this.timer);
    this.request = new AbortController();
    return this.request.signal;
  }

  // A newer read replaces an older one, so a caller waits for the one that answers.
  async refresh(): Promise<void> {
    if (!this.personID || this.pending) return;
    let read = this.reading = this.read(this.personID);
    await read;
    while (read !== this.reading) await (read = this.reading!);
  }

  private async read(personID: number): Promise<void> {
    const signal = this.begin();
    this.loading = true;
    try {
      const { data, error } = await getPersonResearch({ id: personID }, { limit: this.limit }, { ...this.client, signal });
      if (signal.aborted) return;
      if (!data?.providers) {
        this.error = sentence(error?.message || 'Unable to load lookups');
        return;
      }
      const finished = this.data?.providers.some(p => p.waiting && !data.providers.some(next => next.fingerprint === p.fingerprint && next.waiting));
      this.error = undefined;
      this.data = data;
      if (finished) this.onChanged();
    } catch {
      if (!signal.aborted) this.error = 'Unable to load lookups.';
    } finally {
      if (!signal.aborted) {
        this.loading = false;
        if (this.data?.providers.some(p => p.waiting)) this.poll();
      }
    }
  }

  private poll(): void {
    this.timer = setTimeout(() => {
      if (document.hidden) this.poll();
      else void this.refresh();
    }, 5000);
  }

  async showOlder(): Promise<void> {
    if (!this.hasMore || this.pending || this.loading) return;
    this.limit += 20;
    await this.refresh();
  }

  start(fingerprint: string): Promise<void> {
    return this.lookup(fingerprint, false);
  }

  async trackAndStart(): Promise<void> {
    if (this.needsTracking) await this.lookup(this.needsTracking, true);
  }

  private lookup(fingerprint: string, track: boolean): Promise<void> {
    return this.write(async (id, signal) => {
      if (track) {
        const result = await setPersonTracking({ id }, { tracked: true }, { ...this.client, signal });
        if (signal.aborted || !result.response.ok) return result;
        this.onChanged();
      }
      if (this.retry?.fingerprint !== fingerprint) this.retry = { fingerprint, key: crypto.randomUUID() };
      const result = await startPersonResearch({ id }, {
        profile_fingerprint: fingerprint, idempotency_key: this.retry.key,
      }, { ...this.client, signal });
      if (!signal.aborted) {
        if (result.response.ok) this.retry = undefined;
        if (result.error?.error === 'research_not_tracked') this.needsTracking = fingerprint;
      }
      return result;
    });
  }

  isSaved(link: Link, points: Pick<PersonContactPoint, 'address_kind' | 'normalized_value'>[] = []): boolean {
    const url = URL.parse(link.canonical_url)?.href;
    return this.saved.has(link.canonical_url) || (!!url && points.some(point =>
      point.address_kind === 'url' && URL.parse(point.normalized_value)?.href === url));
  }

  saveLink(link: Link): Promise<void> {
    return this.write(async (id, signal) => {
      const result = await savePersonResearchLink({ id, citationId: link.id }, { ...this.client, signal });
      if (!signal.aborted && (result.response.ok || result.error?.error === 'contact_point_exists')) {
        this.saved.add(link.canonical_url);
      }
      return result;
    });
  }

  takeBack(attemptId: number): Promise<void> {
    return this.write(async (id, signal) => {
      const result = await takeBackPersonResearch({ id, attemptId }, { ...this.client, signal });
      if (!signal.aborted) this.takeBackResult = result.data;
      return result;
    });
  }

  private async write(send: (id: number, signal: AbortSignal) => Promise<APIResponse<unknown>>): Promise<void> {
    if (!this.personID || this.pending) return;
    const signal = this.begin();
    this.loading = false;
    this.pending = true;
    this.actionError = undefined;
    this.needsTracking = undefined;
    this.takeBackResult = undefined;
    try {
      const { response, error } = await send(this.personID, signal);
      if (signal.aborted) return;
      if (response.ok || error?.error === 'contact_point_exists') this.onChanged();
      else if (!this.needsTracking) this.actionError = sentence(error?.message || 'Unable to update lookups');
    } catch {
      if (!signal.aborted) this.actionError = 'Unable to update lookups.';
    } finally {
      if (!signal.aborted) {
        this.pending = false;
        await this.refresh();
      }
    }
  }
}
