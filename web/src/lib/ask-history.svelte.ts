import { showFlash } from '@kenn-io/kit-ui';
import { tick } from 'svelte';
import { SvelteMap } from 'svelte/reactivity';
import type { APIClient } from './api/client';
import { clearAskHistory, deleteAskHistory, listAskHistory, pinAskHistory, saveAskHistory } from './api/generated/api/api';
import type { AskHistoryEntry } from './api/generated/models';

type StageUndo = (message: string, undo: () => Promise<void>, expire: () => void, duration: number) => () => void;

export class AskHistory {
  // Only a user action marks the next request for saving. Navigation also fetches answers.
  asked?: string;
  private rows = $state.raw<AskHistoryEntry[]>();
  private pending = new SvelteMap<number, () => void>();
  private deleting = new SvelteMap<number, Promise<boolean>>();
  // A list requested before a DELETE can still contain the deleted row.
  private removedDuringLoad?: Set<number>;
  private generation = 0;
  entries = $derived(this.rows?.filter(({ id }) => !this.pending.has(id) && !this.deleting.has(id)));
  failed = $state(false);

  constructor(private client: APIClient, private stageUndo: StageUndo) {}

  async load() {
    const removed = this.removedDuringLoad = new Set<number>();
    this.failed = false;
    const result = await listAskHistory(this.client).catch(() => undefined);
    if (removed !== this.removedDuringLoad) return;
    this.removedDuringLoad = undefined;
    if (result?.data) this.rows = result.data.entries.filter(row => !removed.has(row.id));
    else this.failed = true;
  }

  async save(question: string, total: number) {
    const generation = this.generation;
    const deletedBefore = new Set(this.pending.keys());
    for (let attempt = 0; attempt < 10; attempt++) {
      const result = await saveAskHistory({ question, result_count: total }, {
        ...this.client, signal: AbortSignal.timeout(20_000),
      }).catch(() => undefined);
      if (!result || generation !== this.generation) return;
      if (result.data) {
        if (deletedBefore.has(result.data.id)) this.cancel(result.data.id);
        if (this.rows || this.removedDuringLoad) await this.load();
        return;
      }
      if (result.response.status !== 503 || result.error?.error !== 'operation_in_progress') return;
    }
  }

  async setPinned({ id, pinned }: AskHistoryEntry) {
    const result = await pinAskHistory({ id }, { pinned: !pinned }, this.client).catch(() => undefined);
    if (result?.response.ok) await this.load();
    else showFlash('Could not update pin', { tone: 'danger' });
  }

  private cancel(id: number) {
    this.pending.get(id)?.();
    this.pending.delete(id);
  }

  remove({ id }: AskHistoryEntry) {
    const undo = async () => {
      this.cancel(id);
      await tick();
      document.querySelector<HTMLElement>(`[data-ask-history="${id}"] button`)?.focus();
    };
    this.pending.set(id, this.stageUndo('Question deleted', undo, () => this.commit(id), 10_000));
  }

  private commit(id: number) {
    if (!this.pending.has(id)) return;
    this.cancel(id);
    const request = deleteAskHistory({ id }, { ...this.client, keepalive: true })
      .then(({ response }) => response.ok || response.status === 404, () => false)
      .then(ok => {
        this.deleting.delete(id);
        if (ok) {
          this.removedDuringLoad?.add(id);
          this.rows = this.rows?.filter(entry => entry.id !== id);
        } else showFlash('Could not delete question', { tone: 'danger' });
        return ok;
      });
    this.deleting.set(id, request);
  }

  async clear() {
    const result = await clearAskHistory(this.client).catch(() => undefined);
    if (!result?.response.ok) return false;
    this.generation++;
    this.removedDuringLoad = undefined;
    for (const id of this.pending.keys()) this.cancel(id);
    this.rows = [];
    this.failed = false;
    return true;
  }

  get hasPendingDeletes() {
    return this.pending.size + this.deleting.size > 0;
  }

  async settle() {
    for (const id of this.pending.keys()) this.commit(id);
    return (await Promise.all(this.deleting.values())).every(Boolean);
  }
}
