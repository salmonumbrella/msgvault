import { debounce } from '@kenn-io/kit-ui';

const SEARCH_DEBOUNCE_MS = 120;

/** Asks the archive after a pause in typing. `done` gets nothing when the request fails. */
export function ask<T>(load: (signal: AbortSignal) => Promise<T>, done: (loaded?: T) => void): () => void {
  const controller = new AbortController();
  const request = debounce(async () => {
    const loaded = await load(controller.signal).catch(() => undefined);
    if (!controller.signal.aborted) done(loaded);
  }, SEARCH_DEBOUNCE_MS);
  request();
  return () => {
    request.cancel();
    controller.abort();
  };
}
