<script lang="ts">
  import { Button, Spinner } from '@kenn-io/kit-ui';
  import { getContext, onDestroy, onMount, tick } from 'svelte';
  import type { APIClient } from '../../api/client';
  import { importPeopleAttachment } from '../../api/generated/api/api';
  import type { PersonImport } from '../../api/generated/models';
  import { publishingBooks } from '../../people/contact-import';
  import Dialog from '../common/Dialog.svelte';
  import InlineNotice from '../common/InlineNotice.svelte';
  import ContactImportReport from './ContactImportReport.svelte';

  let {
    client,
    attachmentID,
    filename,
    onclose,
  }: {
    client: APIClient;
    attachmentID: number;
    filename: string;
    onclose: () => void;
  } = $props();

  type Preview = { report: PersonImport; publishers: string[] | null; expired: boolean };
  type Stage =
    | { step: 'reading' }
    | ({ step: 'preview' | 'saving' } & Preview)
    | { step: 'done'; report: PersonImport }
    | { step: 'error'; message: string; details?: string; retry?: () => void };

  const openDuplicates = getContext<(() => void) | undefined>('msgvault:open-duplicates');
  const contactsSaved = getContext<(() => void) | undefined>('msgvault:contacts-saved');
  // The daemon words these answers for the person reading them.
  const SHOWN_AS_SENT = [404, 413, 422];
  const UNREADABLE = "Couldn't read this contact card.";

  let stage = $state.raw<Stage>({ step: 'reading' });
  let several = $state(false);
  let resultHeading = $state<HTMLElement>();

  // Closing or leaving stops a preview. A save carries no signal: stopping it
  // could leave only part of the file saved.
  const leaving = new AbortController();
  onDestroy(() => leaving.abort());
  onMount(() => void preview());

  async function preview(expired = false): Promise<void> {
    stage = { step: 'reading' };
    const options = { ...client, signal: leaving.signal };
    try {
      const [{ data, error, response }, publishers] = await Promise.all([
        importPeopleAttachment({ attachment_id: attachmentID, apply: false }, options),
        publishingBooks(options),
      ]);
      if (leaving.signal.aborted) return;
      if (data) {
        several = (data.entries?.length ?? 0) > 1;
        stage = { step: 'preview', report: data, publishers, expired };
      } else if (SHOWN_AS_SENT.includes(response.status) && error?.message) {
        stage = { step: 'error', message: error.message };
      } else {
        stage = { step: 'error', message: UNREADABLE, details: error?.message };
      }
    } catch (cause) {
      if (!leaving.signal.aborted) stage = { step: 'error', message: UNREADABLE, details: cause instanceof Error ? cause.message : undefined };
    }
  }

  async function save(held: Preview): Promise<void> {
    stage = { ...held, step: 'saving' };
    const saved = await importPeopleAttachment({ attachment_id: attachmentID, apply: true, preview_token: held.report.preview_token }, client)
      .catch(() => undefined);
    const expired = saved?.error?.error === 'contact_import_preview_required';
    // Part of the file may be saved even when the save failed.
    if (!expired) contactsSaved?.();
    if (leaving.signal.aborted) return;
    if (expired) return preview(true);
    if (saved?.data) {
      stage = { step: 'done', report: saved.data };
      await tick();
      resultHeading?.focus();
    } else if (saved && SHOWN_AS_SENT.includes(saved.response.status) && saved.error?.message) {
      stage = { step: 'error', message: saved.error.message };
    } else {
      stage = {
        step: 'error',
        message: "msgvault couldn't confirm that this was saved. Save again to finish or see the result.",
        details: saved?.error?.message,
        retry: () => void save(held),
      };
    }
  }

  // A double click reaches this before the button is disabled.
  function primary(): void {
    if (stage.step === 'preview') void save(stage);
    else if (stage.step === 'error' && stage.retry) stage.retry();
    else if (stage.step !== 'saving') onclose();
  }

  const primaryLabel = $derived(
    stage.step === 'reading' ? undefined
      : stage.step === 'done' ? 'Done'
      : stage.step === 'error' ? (stage.retry ? 'Save again' : 'Close')
      : 'Save',
  );
  const review = $derived(stage.step === 'done' && stage.report.counts.review > 0);
  // One card is headed by its person, several by their file.
  const subject = (report: PersonImport) => (!several && report.entries?.[0]?.name) || report.file_name;

  function resultTitle(report: PersonImport): string {
    const { created, with_history, matched, review } = report.counts;
    if (created + with_history + matched + review === 0) return `Nothing was saved from ${report.file_name}`;
    return several ? `Saved contacts from ${report.file_name}` : `Saved ${subject(report)}`;
  }
</script>

{#snippet reviewButton()}
  <Button label="Review possible duplicates" onclick={() => { openDuplicates?.(); onclose(); }} />
{/snippet}

<Dialog
  title={several ? 'Save contacts' : 'Save contact'}
  {onclose}
  {primaryLabel}
  onprimary={primary}
  busy={stage.step === 'saving'}
  cancellable={stage.step === 'preview' || stage.step === 'saving' || (stage.step === 'error' && stage.retry !== undefined)}
  cancelLabel={stage.step === 'error' ? 'Close' : 'Cancel'}
  footerStart={review ? reviewButton : undefined}
>
  <div class="save-contact">
    {#if stage.step === 'reading'}
      <p class="working" role="status">
        <span aria-hidden="true"><Spinner size={14} label="" /></span>
        Reading {filename}…
      </p>
    {:else if stage.step === 'preview' || stage.step === 'saving'}
      {#if stage.expired}<InlineNotice tone="info" message="The earlier preview expired. Check this one, then save." />{/if}
      <div class="title">
        <h3>{subject(stage.report)}</h3>
        <p>Nothing is saved yet.</p>
      </div>
      <ContactImportReport report={stage.report} named={several} publishers={stage.publishers} />
    {:else if stage.step === 'done'}
      <h3 tabindex="-1" bind:this={resultHeading}>{resultTitle(stage.report)}</h3>
      <ContactImportReport report={stage.report} named={several} />
    {:else if stage.step === 'error'}
      <InlineNotice message={stage.message} details={stage.details} />
    {/if}
  </div>
</Dialog>

<style>
  .save-contact {
    display: flex;
    flex-direction: column;
    gap: var(--space-5);
    min-width: 0;
  }
  .title {
    display: flex;
    flex-direction: column;
    gap: var(--space-2);
  }
  .working {
    display: flex;
    align-items: center;
    gap: var(--space-3);
  }
  h3,
  p {
    margin: 0;
    overflow-wrap: anywhere;
    text-wrap: pretty;
  }
  h3 {
    font-size: var(--font-size-md);
  }
</style>
