import type { APIClient } from '../api/client';
import { listMapViews, saveMapViews } from '../api/generated/api/api';
import type { MapView, MapViews as ViewsDocument } from '../api/generated/models';

type Edit = (views: MapView[]) => MapView[] | string;
export type ViewLocation = Pick<MapView, 'west' | 'south' | 'east' | 'north' | 'query'>;

const viewsChanged = 'Your views have changed. Open Views to check them, then try again.';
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
  /** The IDs seen, in order, so a deleted view keeps a place to go back to. */
  #order: number[] = [];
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
    const order = data.views.map(view => view.id);
    // A missing ID goes back before the one that followed it, which working from the end has placed.
    for (let index = this.#order.length - 1; index >= 0; index--) {
      const id = this.#order[index]!;
      if (order.includes(id)) continue;
      const next = order.indexOf(this.#order[index + 1]!);
      order.splice(next < 0 ? order.length : next, 0, id);
    }
    this.#order = order;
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
  change(edit: Edit, saved?: (views: MapView[]) => void): Promise<string | null> {
    const result = this.#pending.then(async () => {
      if (!this.list) return saveFailed;
      const views = edit(this.list.map(view => ({ ...view })));
      if (typeof views === 'string') return views;
      const { data, response, error } = await saveMapViews({ revision: this.#revision, views }, this.#client);
      if (data) {
        this.#apply(data);
        saved?.(data.views);
        return null;
      }
      if (response.status === 409) {
        await this.#reload();
        return viewsChanged;
      }
      return error?.error === 'invalid_map_views' && error.message ? error.message : saveFailed;
    }).catch(() => saveFailed);
    this.#pending = result.then(() => {});
    return result;
  }

  save(name: string, location: ViewLocation) {
    return this.change(views => [...views, { ...location, id: 0, name }],
      views => this.choose(views[views.length - 1]!));
  }

  #replace(view: MapView, replacement: MapView | null, saved: (views: MapView[]) => void, updating = false) {
    return this.change(views => {
      const index = views.findIndex(item => matches(item, view));
      if (index < 0) {
        return updating
          ? `“${view.name}” was changed or deleted in another browser. If it's still listed, choose it to see the new version before you update it.`
          : viewsChanged;
      }
      if (replacement) views[index] = replacement;
      else views.splice(index, 1);
      return views;
    }, saved);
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
    return this.#replace(view, null, () => removed?.());
  }

  /** Puts a view back before the first listed view that came after it, else at the end. */
  restore(view: MapView) {
    return this.change(views => {
      const later = new Set(this.#order.slice(this.#order.indexOf(view.id) + 1));
      const next = views.findIndex(item => later.has(item.id));
      views.splice(next < 0 ? views.length : next, 0, view);
      return views;
    });
  }

  /** Gives `view` the place of `target`. */
  move(view: MapView, target: MapView) {
    return this.change(views => {
      const from = views.findIndex(item => item.id === view.id);
      const to = views.findIndex(item => item.id === target.id);
      if (from < 0 || to < 0) return viewsChanged;
      views.splice(to, 0, ...views.splice(from, 1));
      return views;
    });
  }
}
