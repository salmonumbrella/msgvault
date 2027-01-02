import { createBrowserRequestID } from '../api/request-id';
import type { APIClient } from '../api/client';
import {
  getPersonResearch, savePersonResearchLink, setPersonTracking, startPersonResearch, takeBackPersonResearch,
} from '../api/generated/api/api';
import type { PersonResearchResponse, PersonResearchTakeBack } from '../api/generated/models';
import type { APIResponse } from '../api/runtime';
import { sentence } from '../settings/local-embeddings';

export class ResearchController {
  data = $state.raw<PersonResearchResponse>();
  pending = $state(false);
  error = $state<string>();
  actionError = $state<string>();
  needsTracking = $state<string>();
  takeBackResult = $state.raw<PersonResearchTakeBack>();
  private personID?: number;
  private request?: AbortController;
  private reading?: Promise<void>;
  private timer?: ReturnType<typeof setTimeout>;

  constructor(private client: APIClient, private onChanged: () => void) {}

  async setPerson(id: number): Promise<void> {
    if (id !== this.personID) {
      this.destroy();
      this.personID = id;
      this.data = undefined;
      this.needsTracking = undefined;
      this.error = undefined;
      this.actionError = undefined;
      this.takeBackResult = undefined;
    }
    await this.refresh();
  }

  destroy(): void {
    this.request?.abort();
    clearTimeout(this.timer);
    this.personID = undefined;
    this.pending = false;
  }

  private begin(): AbortSignal {
    this.request?.abort();
    clearTimeout(this.timer);
    this.request = new AbortController();
    return this.request.signal;
  }

  // A newer read replaces an older one, so a caller waits for the one that answers.
  async refresh(until = Date.now() + 300_000): Promise<void> {
    if (!this.personID || this.pending) return;
    let read = this.reading = this.read(this.personID, until);
    await read;
    while (read !== this.reading) await (read = this.reading!);
  }

  private async read(personID: number, until: number): Promise<void> {
    const signal = this.begin();
    try {
      const { data, error } = await getPersonResearch({ id: personID }, { limit: 200 }, { ...this.client, signal });
      if (signal.aborted) return;
      if (!data?.providers) {
        this.error = sentence(error?.message || 'Unable to load lookups');
        return;
      }
      const previous = this.data;
      const finished = previous && data.attempts.some(({ attempt }) =>
        attempt.state === 'succeeded' && !previous.attempts.some(({ attempt: old }) =>
          old.id === attempt.id && old.state === 'succeeded'));
      this.error = undefined;
      this.data = data;
      if (finished) this.onChanged();
    } catch {
      if (!signal.aborted) this.error = 'Unable to load lookups.';
    } finally {
      const waiting = this.data?.providers.some(p => p.waiting);
      if (!signal.aborted && (this.error || waiting)) {
        if (Date.now() < until) this.timer = setTimeout(() => void this.refresh(until), 5000);
        else if (waiting) this.error = 'Stopped checking for results.';
      }
    }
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
      const result = await startPersonResearch({ id }, {
        profile_fingerprint: fingerprint, idempotency_key: createBrowserRequestID(),
      }, { ...this.client, signal });
      if (!signal.aborted && result.error?.error === 'research_not_tracked') this.needsTracking = fingerprint;
      return result;
    });
  }

  saveLink(citationId: number): Promise<void> {
    return this.write(async (id, signal) => {
      const result = await savePersonResearchLink({ id, citationId }, { ...this.client, signal });
      if (!signal.aborted && (result.response.ok || result.error?.error === 'contact_point_exists')) {
        this.onChanged();
      }
      return result;
    });
  }

  takeBack(attemptId: number): Promise<void> {
    return this.write(async (id, signal) => {
      const result = await takeBackPersonResearch({ id, attemptId }, { ...this.client, signal });
      if (!signal.aborted && result.response.ok) {
        this.takeBackResult = result.data;
        this.onChanged();
      }
      return result;
    });
  }

  private async write(send: (id: number, signal: AbortSignal) => Promise<APIResponse<unknown>>): Promise<void> {
    if (!this.personID || this.pending) return;
    const signal = this.begin();
    this.pending = true;
    this.actionError = undefined;
    this.needsTracking = undefined;
    this.takeBackResult = undefined;
    try {
      const { response, error } = await send(this.personID, signal);
      if (signal.aborted) return;
      if (!response.ok && error?.error !== 'contact_point_exists' && !this.needsTracking) {
        this.actionError = sentence(error?.message || 'Unable to update lookups');
      }
    } catch {
      if (signal.aborted) return;
      this.actionError = 'Unable to update lookups.';
      this.onChanged(); // The server may have committed the write.
    } finally {
      if (!signal.aborted) {
        this.pending = false;
        await this.refresh();
      }
    }
  }
}
