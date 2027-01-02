<script lang="ts">
  import { NumberInput, TextInput } from '@kenn-io/kit-ui';
  import type { AttributeDefinition } from '../../api/generated/models';
  import { editorKind } from './attribute-value';

  interface Props {
    definition: AttributeDefinition;
    value: string;
    inputID?: string;
    ariaLabel?: string;
    ariaDescribedby?: string;
    disabled?: boolean;
  }

  const id = $props.id();
  let { definition, value = $bindable(), inputID = id, ariaLabel = definition.label, ariaDescribedby, disabled = false }: Props = $props();
  const kind = $derived(editorKind(definition));

  function numericDraft(text: string): number | null {
    if (text.trim() === '') return null;
    const parsed = Number(text);
    return Number.isFinite(parsed) ? parsed : null;
  }

  function setNumber(next: number | null): void {
    value = next === null ? '' : String(next);
  }
</script>

{#if kind === 'choice'}
  <select
    id={inputID} aria-label={ariaLabel} aria-describedby={ariaDescribedby}
    bind:value
    {disabled}
  >
    <option value="" disabled>Select a value</option>
    {#each definition.options?.choices ?? [] as choice (choice.value)}
      <option value={choice.value}>{choice.label}</option>
    {/each}
  </select>
{:else if kind === 'timestamp'}
  <TextInput
    id={inputID}
    {ariaLabel}
    {ariaDescribedby}
    bind:value
    placeholder="2026-08-28T14:30:45Z"
    block
    size="lg"
    {disabled}
  />
{:else if kind === 'json'}
  <textarea id={inputID} aria-label={ariaLabel} aria-describedby={ariaDescribedby} bind:value spellcheck="false" {disabled}></textarea>
{:else if kind === 'number'}
  <div class="number-control">
    <NumberInput
      id={inputID}
      {ariaLabel}
      {ariaDescribedby}
      value={numericDraft(value)}
      step={definition.value_type === 'integer' ? 1 : 0.01}
      oninput={setNumber}
      {disabled}
      block
      size="lg"
    />
    {#if definition.options?.unit}<span>{definition.options.unit}</span>{/if}
  </div>
{:else if kind === 'person'}
  <NumberInput
    id={inputID}
    {ariaLabel}
    {ariaDescribedby}
    min={1}
    step={1}
    value={numericDraft(value)}
    oninput={setNumber}
    {disabled}
    block
    size="lg"
  />
{:else if definition.field_type === 'textarea'}
  <textarea
    id={inputID} aria-label={ariaLabel} aria-describedby={ariaDescribedby}
    bind:value
    {disabled}
  ></textarea>
{:else}
  <TextInput
    id={inputID}
    {ariaLabel}
    {ariaDescribedby}
    bind:value
    type={definition.field_type === 'email'
      ? 'email'
      : definition.field_type === 'url'
        ? 'url'
        : definition.field_type === 'phone'
          ? 'tel'
          : 'text'}
    block
    size="lg"
    {disabled}
  />
{/if}

<style>
  select,
  textarea {
    box-sizing: border-box;
    width: 100%;
    min-height: var(--field-h);
    padding: 0 var(--space-box);
    border: 1px solid var(--border-default);
    border-radius: var(--radius-md);
    background: var(--bg-surface);
    color: var(--text-primary);
    font: inherit;
    font-size: var(--field-font-size);
    line-height: var(--type-body-line);
  }
  textarea {
    min-height: 80px;
    padding: var(--space-group) var(--space-box);
    resize: vertical;
  }
  select:focus-visible,
  textarea:focus-visible {
    outline: var(--focus-ring);
    outline-offset: 2px;
  }
  .number-control {
    display: flex;
    align-items: center;
    gap: var(--space-group);
    color: var(--text-muted);
    font-size: var(--type-meta-size);
  }
  .number-control :global(.kit-number-input) {
    flex: 1;
    min-width: 0;
  }
</style>
