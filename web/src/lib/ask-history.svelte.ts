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
  private view?: symbol;
  private hidden = new SvelteMap<number, symbol>();
  private staged: number[] = [];
  private cancelUndo?: () => void;
  private writes: Promise<unknown> = Promise.resolve();
  private deletes = new Set<Promise<boolean>>();
  entries = $derived(this.rows?.filter(({ id }) => !this.hidden.has(id)));
  failed = $state(false);

  constructor(private client: APIClient, private stageUndo: StageUndo) {}

  private enqueue<T>(task: () => Promise<T>) {
    return this.writes = this.writes.then(task, task);
  }

  private writeClient() {
    return { ...this.client, signal: AbortSignal.timeout(20_000) };
  }

  async load() {
    const view = this.view = Symbol();
    this.failed = false;
    const result = await listAskHistory(this.client).catch(() => undefined);
    if (view !== this.view) return;
    if (result?.data) this.rows = result.data.entries;
    else this.failed = true;
  }

  close() {
    this.view = this.rows = undefined;
  }

  async save(question: string, total: number) {
    const hidden = new Map(this.hidden);
    const saved = await this.enqueue(async () => {
      for (let attempt = 0; attempt < 10; attempt++) {
        const result = await saveAskHistory({ question, result_count: total }, this.writeClient()).catch(() => undefined);
        if (result?.data) {
          const { id } = result.data;
          if (hidden.has(id) && hidden.get(id) === this.hidden.get(id)) {
            this.hidden.delete(id);
            this.staged = this.staged.filter(entry => entry !== id);
            if (!this.staged.length) this.takeStaged();
          }
          return true;
        }
        if (result?.response.status !== 503 || result.error?.error !== 'operation_in_progress') break;
      }
      return false;
    });
    if (saved && this.view) await this.load();
  }

  async setPinned({ id, pinned }: AskHistoryEntry) {
    const result = await pinAskHistory({ id }, { pinned: !pinned }, this.client).catch(() => undefined);
    if (!result?.response.ok) showFlash('Could not update pin', { tone: 'danger' });
    else if (this.view) await this.load();
  }

  remove({ id }: AskHistoryEntry) {
    this.hidden.set(id, Symbol());
    this.staged.push(id);
    const message = this.staged.length === 1 ? 'Question deleted' : 'Questions deleted';
    const undo = async () => {
      const ids = this.takeStaged();
      for (const entry of ids) this.hidden.delete(entry);
      await tick();
      document.querySelector<HTMLElement>(`[data-ask-history="${ids.at(-1)}"] button`)?.focus();
    };
    const previous = this.cancelUndo;
    this.cancelUndo = this.stageUndo(message, undo, () => void this.settle(), 10_000);
    previous?.();
  }

  private takeStaged() {
    this.cancelUndo?.();
    this.cancelUndo = undefined;
    return this.staged.splice(0);
  }

  clear() {
    return this.enqueue(async () => {
      const result = await clearAskHistory(this.writeClient()).catch(() => undefined);
      if (!result?.response.ok) return false;
      if (this.view) this.view = Symbol();
      this.takeStaged();
      this.rows = [];
      this.failed = false;
      return true;
    });
  }

  private async deleteQuestion(id: number) {
    if (!this.hidden.has(id)) return true;
    const result = await deleteAskHistory({ id }, { ...this.writeClient(), keepalive: true }).catch(() => undefined);
    if (result?.response.ok || result?.response.status === 404) return true;
    this.hidden.delete(id);
    showFlash('Could not delete question', { tone: 'danger' });
    return false;
  }

  async settle() {
    const ids = this.takeStaged();
    if (ids.length) {
      const request = this.enqueue(async () => {
        const results = await Promise.all(ids.map(id => this.deleteQuestion(id)));
        return results.every(Boolean);
      });
      this.deletes.add(request);
      void request.then(() => this.deletes.delete(request));
    }
    return (await Promise.all(this.deletes)).every(Boolean);
  }
}
