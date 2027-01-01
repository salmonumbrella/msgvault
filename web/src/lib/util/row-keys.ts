export function editableTarget(target: EventTarget | null): boolean {
  return target instanceof Element
    && Boolean(target.closest('input, textarea, select, [contenteditable]:not([contenteditable="false"])'));
}

export function focusRow(target: HTMLElement | null | undefined, rowSelector: string): void {
  target?.focus({ preventScroll: true });
  target?.closest(rowSelector)?.scrollIntoView({ block: 'nearest' });
}

export function handleRowKey(event: KeyboardEvent, rowSelector: string, focusSelector: string): void {
  // A key something inside the rows already took, such as an arrow in an open menu, doesn't also move the row.
  if (event.defaultPrevented) return;
  if (editableTarget(event.target) || event.metaKey || event.ctrlKey || event.altKey) return;
  const container = event.currentTarget;
  if (!(container instanceof HTMLElement)) return;
  const targets = Array.from(container.querySelectorAll<HTMLElement>(focusSelector));
  if (!targets.length) return;
  const active = document.activeElement?.closest(rowSelector);
  const current = active ? targets.findIndex((target) => active.contains(target)) : -1;
  let index: number;
  if (event.key === 'j' || event.key === 'ArrowDown') index = current + 1;
  else if (event.key === 'k' || event.key === 'ArrowUp') index = current - 1;
  else if (event.key === 'Home') index = 0;
  else if (event.key === 'End') index = targets.length - 1;
  else return;
  event.preventDefault();
  event.stopPropagation();
  focusRow(targets[Math.max(0, Math.min(targets.length - 1, index))], rowSelector);
}
