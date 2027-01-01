<script lang="ts">
  import { appShortcuts, Button, Modal, TextInput } from '@kenn-io/kit-ui';
  import { onMount, untrack } from 'svelte';

  interface Props {
    title: string;
    submitLabel: string;
    initialName?: string;
    /** What saving leaves out. */
    note?: string;
    /** Returns the rule that refused the name, or null after saving. */
    onSave: (name: string) => Promise<string | null>;
    onclose: () => void;
  }

  let { title, submitLabel, initialName = '', note = '', onSave, onclose }: Props = $props();
  let name = $state(untrack(() => initialName));
  let nameInput = $state<HTMLInputElement>();
  let saving = $state(false);
  let error = $state('');

  // Not TextInput's autofocus: it focuses before Modal's focus trap records the
  // element to restore on close, so closing would drop focus to the body.
  // The dialog's own scope keeps Escape and the shell shortcuts away from the page behind it.
  onMount(() => {
    nameInput?.select();
    nameInput?.focus();
    return appShortcuts.pushScope('map-view-dialog');
  });

  async function save(): Promise<void> {
    if (!name.trim() || saving) return;
    saving = true;
    error = '';
    const refusal = await onSave(name.trim());
    saving = false;
    if (refusal) error = refusal;
    else onclose();
  }

  function requestClose(): void {
    if (!saving) onclose();
  }
</script>

<Modal {title} onclose={requestClose} closeOnOverlayClick={!saving}>
  <form
    aria-busy={saving}
    onsubmit={(event) => {
      event.preventDefault();
      void save();
    }}
  >
    <label>Name<TextInput ariaLabel="Name" bind:value={name} bind:inputEl={nameInput} autocomplete="off" block /></label>
    {#if note}<p class="note">{note}</p>{/if}
    {#if error}<p class="error" role="alert">{error}</p>{/if}
    <div class="actions">
      <Button surface="soft" label="Cancel" disabled={saving} onclick={requestClose} />
      <Button type="submit" tone="info" surface="solid" label={submitLabel} disabled={saving || !name.trim()} />
    </div>
  </form>
</Modal>

<style>
  form {
    display: grid;
    gap: var(--space-4);
    min-width: min(28rem, 80vw);
  }
  label {
    display: grid;
    gap: var(--space-1);
    color: var(--text-muted);
    font-size: var(--font-size-xs);
  }
  p {
    margin: 0;
    font-size: var(--font-size-sm);
    overflow-wrap: anywhere;
  }
  .note {
    color: var(--text-muted);
  }
  .error {
    color: var(--text-danger);
  }
  .actions {
    display: flex;
    justify-content: flex-end;
    gap: var(--space-2);
  }
</style>
