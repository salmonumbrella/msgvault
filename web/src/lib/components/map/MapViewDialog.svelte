<script lang="ts">
  import { TextInput } from '@kenn-io/kit-ui';
  import { onMount, untrack } from 'svelte';
  import Dialog from '../common/Dialog.svelte';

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
  onMount(() => {
    nameInput?.select();
    nameInput?.focus();
  });

  async function save(): Promise<void> {
    if (saving) return;
    saving = true;
    error = '';
    const refusal = await onSave(name);
    saving = false;
    if (refusal) error = refusal;
    else onclose();
  }
</script>

<Dialog {title} width="small" {onclose} primaryLabel={submitLabel} onprimary={() => void save()} busy={saving}>
  <!-- With one field and no submit button, Enter submits. -->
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
  </form>
</Dialog>

<style>
  form {
    display: grid;
    gap: var(--space-pane);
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
  }
  .note {
    color: var(--text-muted);
  }
  .error {
    color: var(--text-danger);
  }
</style>
