import type { APIClient } from '../api/client';
import { listMapViews, saveMapViews } from '../api/generated/api/api';
import type { MapView, MapViews as ViewsDocument } from '../api/generated/models';

type Edit = (views: MapView[]) => MapView[] | string;
export type ViewLocation = Pick<MapView, 'west' | 'south' | 'east' | 'north' | 'query'>;

const orderChanged = 'The order changed in another browser. Check it, then try again.';
const saveFailed = "Couldn't save your views. Try again.";

function matches(a: MapView, b: MapView) {
  return a.id === b.id && a.name === b.name && a.query === b.query &&
    a.west === b.west && a.east === b.east && a.south === b.south && a.north === b.north;
}

export class MapViews {
  list = $state.raw<MapView[] | null>(null);
  failed = $state(false);
  last = $state.raw<MapView | null>(null);
  #revision = 0;
  #client: APIClient;
  #pending = Promise.resolve();

  constructor(client: APIClient) { this.#client = client; }

  choose(view: MapView) {
    this.last = { ...view };
  }

  // Serialize reads too, so a panel refresh can't undo a completed write.
  load() {
    return this.#pending = this.#pending.then(() => this.#reload());
  }

  #apply(data: ViewsDocument) {
    this.#revision = data.revision;
    this.list = data.views;
    this.failed = false;
  }

  async #reload() {
    this.failed = false;
    try {
      const { data } = await listMapViews(this.#client);
      if (data) { this.#apply(data); return; }
    } catch { /* Show Retry and leave a bookmarked view in the address. */ }
    this.failed = true;
  }

  /** Return a user-facing refusal, or null after saving. */
  change(edit: Edit, options: { move?: boolean; saved?: (views: MapView[]) => void } = {}): Promise<string | null> {
    const revision = this.#revision;
    const result = this.#pending.then(async () => {
      for (let attempt = 0; attempt < 2; attempt++) {
        if (!this.list) return saveFailed;
        if (options.move && (attempt || revision !== this.#revision)) return orderChanged;
        const views = edit(this.list.map(view => ({ ...view })));
        if (typeof views === 'string') return views;
        const { data, response, error } = await saveMapViews({ revision: this.#revision, views }, this.#client);
        if (data) {
          this.#apply(data);
          options.saved?.(data.views);
          return null;
        }
        if (response.status !== 409) {
          return error?.error === 'invalid_map_views' && error.message ? error.message : saveFailed;
        }
        await this.#reload();
      }
      return 'Saved views changed in another browser. Check them, then try again.';
    }).catch(() => saveFailed);
    this.#pending = result.then(() => {});
    return result;
  }

  save(name: string, location: ViewLocation) {
    return this.change(views => [...views, { ...location, id: 0, name }], {
      saved: views => this.choose(views[views.length - 1])
    });
  }

  #replace(view: MapView, replacement: MapView | null, saved: (views: MapView[]) => void, updating = false) {
    return this.change(views => {
      const index = views.findIndex(item => matches(item, view));
      if (index < 0) {
        const action = updating
          ? "If it's still listed, choose it to see the new version before you update it."
          : 'Check your views, then try again.';
        return `“${view.name}” was changed or deleted in another browser. ${action}`;
      }
      if (replacement) views[index] = replacement;
      else views.splice(index, 1);
      return views;
    }, { saved });
  }

  update(view: MapView, location: ViewLocation) {
    return this.#replace(view, { ...location, id: view.id, name: view.name }, views => {
      // Another view may have been chosen while this one was being saved.
      if (this.last?.id === view.id) this.choose(views.find(item => item.id === view.id)!);
    }, true);
  }

  rename(view: MapView, name: string) {
    return this.#replace(view, { ...view, name }, views => {
      if (this.last?.id === view.id) this.last = { ...this.last, name: views.find(item => item.id === view.id)!.name };
    });
  }

  /** `removed` runs in the same tick as the list changes. */
  remove(view: MapView, removed?: () => void) {
    return this.#replace(view, null, () => {
      if (this.last?.id === view.id) this.last = null;
      removed?.();
    });
  }

  /** Puts a view back before the first of `following` still listed, else at the end. */
  restore(view: MapView, following: number[]) {
    return this.change(views => {
      const next = following.map(id => views.findIndex(item => item.id === id)).find(index => index >= 0);
      views.splice(next ?? views.length, 0, view);
      return views;
    });
  }

  move(view: MapView, index: number) {
    return this.change(views => {
      const from = views.findIndex(item => matches(item, view));
      if (from < 0) return orderChanged;
      views.splice(from, 1);
      views.splice(index, 0, view);
      return views;
    }, { move: true });
  }
}
