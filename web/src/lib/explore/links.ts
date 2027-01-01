import { defaultExploreURLState, serializeExploreURLState } from './state.svelte';

/** The address of a person's page, for a link to copy or open in a new tab. */
export function personHref(id: number): string {
  return `/${serializeExploreURLState({ ...defaultExploreURLState, workspace: 'relationships', directoryPersonID: id })}`;
}

/** Runs action for a plain click. A modified click keeps the browser's own behavior, such as opening a new tab. */
export function followLink(event: MouseEvent, action: (() => void) | undefined): void {
  if (!action || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  action();
}
