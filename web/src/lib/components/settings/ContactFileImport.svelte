<script module lang="ts">
  import { importPeopleFile, listCardDAVBooks, listPersonImports } from '../../api/generated/api/api';
  import type { PersonImport } from '../../api/generated/models';
  import type { ImportSourceOption } from '../../people/contact-import';

  // What a save sends; a failed one sends it again with the same preview token.
  type Sent = { file: File; from: ImportSourceOption; report: PersonImport };
  type Saved = Sent & { saved: Awaited<ReturnType<typeof importPeopleFile>> | undefined };

  // The latest save, kept until a page has shown how it ended. It outlives the
  // page that started it, so a page mounted during or after it can show that.
  let saving: Promise<Saved> | undefined;

  // Nothing was saved: msgvault restarted or the file changed since the preview.
  const previewExpired = ({ saved }: Saved) => saved?.error?.error === 'contact_import_preview_required';
</script>

<script lang="ts">
  import {
    Button,
    Disclosure,
    FileDropZone,
    Setting,
    SettingsSection,
    Spinner,
    StructuredList,
    StructuredListRow,
    Tabs,
  } from '@kenn-io/kit-ui';
  import { getContext, onDestroy, onMount, tick } from 'svelte';
  import type { APIClient } from '../../api/client';
  import {
    IMPORT_SOURCES,
    MAX_IMPORT_BYTES,
    entryReason,
    leftOutText,
    reportLines,
    type ImportSource,
  } from '../../people/contact-import';
  import { formatDateTime } from '../../util/format';
  import InlineNotice from '../common/InlineNotice.svelte';

  let {
    client,
    onDirectoryChange = undefined,
  }: {
    client: APIClient;
    onDirectoryChange?: () => void | Promise<void>;
  } = $props();

  type Preview = {
    step: 'preview';
    file: File;
    from: ImportSourceOption;
    report: PersonImport;
    /** Books that publish everyone saved; undefined when they couldn't be read. */
    publishers: string[] | undefined;
    expired: boolean;
  };
  type Stage =
    | { step: 'idle' }
    | { step: 'reading'; file: File }
    | { step: 'importing' }
    | Preview
    | { step: 'done'; file: File; report: PersonImport }
    | { step: 'error'; message: string; details?: string; retry?: () => void };

  const openDuplicates = getContext<(() => void) | undefined>('msgvault:open-duplicates');
  const remembered = new Setting<ImportSource>('msgvault.contactImportSource', 'apple', {
    parse: (text) => IMPORT_SOURCES.find(({ id }) => id === text)?.id,
  });
  // Read once: another browser tab choosing a source must not move this page off its preview.
  let chosen = $state(remembered.value);
  const source = $derived(IMPORT_SOURCES.find(({ id }) => id === chosen) ?? IMPORT_SOURCES[0]);

  let stage = $state.raw<Stage>(saving ? { step: 'importing' } : { step: 'idle' });
  const busy = $derived(stage.step === 'reading' || stage.step === 'importing');
  let recent = $state.raw<PersonImport[]>([]);
  let recentFailed = $state(false);
  let resultHeading = $state<HTMLElement>();

  // Leaving the page stops reads and previews. A save carries no signal: stopping
  // it would end the import between batches.
  const leaving = new AbortController();
  onDestroy(() => leaving.abort());
  onMount(() => {
    void loadRecent();
    void saving?.then(settle);
  });

  async function loadRecent(): Promise<void> {
    const read = await listPersonImports({ ...client, signal: leaving.signal }).catch(() => undefined);
    if (leaving.signal.aborted) return;
    recentFailed = !read?.data;
    if (read?.data) recent = read.data.imports;
  }

  function fail(message: string, details?: string, retry?: () => void): void {
    stage = { step: 'error', message, details, retry };
  }

  async function preview(file: File, from: ImportSourceOption, expired = false): Promise<void> {
    if (file.size > MAX_IMPORT_BYTES) return fail('This file is larger than 10 MB. Split it and import each part.');
    stage = { step: 'reading', file };
    const options = { ...client, signal: leaving.signal };
    try {
      const [{ data, error, response }, books] = await Promise.all([
        importPeopleFile(file, { format: from.format, file_name: file.name, dry_run: true }, options),
        listCardDAVBooks(undefined, options).then((read) => read.data?.books, () => undefined),
      ]);
      if (leaving.signal.aborted) return;
      if (data) {
        const publishers = books?.filter((book) => book.publish_policy === 'all').map((book) => book.name);
        stage = { step: 'preview', file, from, report: data, publishers, expired };
      } else if (response.status === 413) {
        fail('This file has more than 5,000 contacts. Split it and import each part.');
      } else if (response.status === 422) {
        fail('No contact that can be imported was found. Groups, unreadable cards and entries without a name are skipped, so check the file.');
      } else if (response.status === 400) {
        const article = from.id === 'apple' ? 'an' : 'a';
        fail(`msgvault can't read this as ${article} ${from.label} export. Check that you picked the right tab.`, error?.message);
      } else {
        fail("Couldn't preview this file.", error?.message);
      }
    } catch (cause) {
      if (!leaving.signal.aborted) fail("Couldn't preview this file.", cause instanceof Error ? cause.message : undefined);
    }
  }

  async function save({ file, from, report }: Sent): Promise<void> {
    const changed = onDirectoryChange;
    stage = { step: 'importing' };
    const request = importPeopleFile(file, { format: from.format, file_name: file.name, preview_token: report.preview_token }, client)
      .catch(() => undefined)
      .then((saved) => ({ saved, file, from, report }));
    saving = request;
    const ended = await request;
    if (!previewExpired(ended)) void changed?.();
    await settle(ended);
  }

  /** Shows how a save ended, on the page that started it or one opened later. */
  async function settle(ended: Saved): Promise<void> {
    if (leaving.signal.aborted) return;
    // No newer save can be in flight: the controls stay disabled until here.
    saving = undefined;
    const { saved, file, from, report } = ended;
    if (previewExpired(ended)) return preview(file, from, true);
    if (saved?.data) stage = { step: 'done', file, report: saved.data };
    else fail("msgvault couldn't confirm that the import finished. Anyone already saved stays saved. Import again to finish or see the result.", saved?.error?.message, () => void save({ file, from, report }));
    void loadRecent();
    await tick();
    resultHeading?.focus();
  }
</script>

{#snippet lines(report: PersonImport)}
  <div class="lines">
    {#each reportLines(report.counts, report.left_out) as line (line.key)}
      {@const entries = report.entries?.filter((entry) => entry.outcome === line.key) ?? []}
      {#if line.key === 'left_out'}
        <Disclosure variant="plain" title={line.text}>
          <ul>
            {#each report.left_out as item (`${item.kind} ${item.reason}`)}<li>{leftOutText(item)}</li>{/each}
          </ul>
        </Disclosure>
      {:else if entries.length > 0}
        <Disclosure variant="plain" title={line.text}>
          <ul>
            {#each entries as entry (entry.ordinal)}
              <li>{entry.name || `Entry ${entry.ordinal}`}{entry.error ? `: ${entryReason(entry.error)}` : ''}</li>
            {/each}
          </ul>
        </Disclosure>
      {:else}
        <p>{line.text}</p>
      {/if}
    {/each}
  </div>
  {#if report.counts.review > 0}
    <p class="note">Contacts to review may be saved as separate people. They aren't included in the new people count.</p>
  {/if}
{/snippet}

<SettingsSection title="Import contacts from a file">
  <fieldset class="import" disabled={busy}>
    <Tabs
      tabs={IMPORT_SOURCES.map(({ id, label }) => ({ id, label }))}
      value={source.id}
      onchange={(id) => {
        chosen = id as ImportSource;
        remembered.set(chosen);
        stage = { step: 'idle' };
      }}
      ariaLabel="Export source"
    >
      {#snippet children(id)}
        <div class="source">
          <FileDropZone
            accept={source.accept}
            hint={source.hint}
            onfile={(file) => void preview(file, source)}
            onreject={() => fail(`Choose a ${source.accept} file.`)}
            onmultiple={() => fail('Drop one file at a time.')}
          />
          {#key id}
            <Disclosure variant="plain" title="How do I get this file?">
              <ol>
                {#each source.howTo as step (step)}<li>{step}</li>{/each}
              </ol>
            </Disclosure>
          {/key}
        </div>
      {/snippet}
    </Tabs>

    {#if stage.step === 'reading' || stage.step === 'importing'}
      <p class="working" role="status">
        <span aria-hidden="true"><Spinner size={14} label="" /></span>
        {stage.step === 'reading' ? `Reading ${stage.file.name}…` : 'Importing contacts…'}
      </p>
    {:else if stage.step === 'preview'}
      {@const held = stage}
      <div class="report">
        {#if held.expired}<InlineNotice tone="info" message="The earlier preview expired. Check this one, then import." />{/if}
        <div class="title">
          <h4>Preview of {held.file.name}</h4>
          <p>Nothing is saved yet.</p>
        </div>
        {@render lines(held.report)}
        {#if held.from.id === 'facebook'}<p class="note">If you've imported Facebook friends before, a newer export adds them all again.</p>{/if}
        {#if held.publishers === undefined}
          <InlineNotice tone="warning" message="Couldn't check your address books. If one is set to publish everyone, new people from this file may be published too." />
        {:else}
          {#each held.publishers as name, index (index)}
            <InlineNotice tone="warning" message={`${name} is set to publish everyone you save. New people from this file can be published there when it syncs.`} />
          {/each}
        {/if}
        <div class="actions">
          <Button label="Import" tone="info" surface="solid" onclick={() => void save(held)} />
          <Button label="Cancel" onclick={() => (stage = { step: 'idle' })} />
        </div>
      </div>
    {:else if stage.step === 'done'}
      <div class="report">
        <h4 tabindex="-1" bind:this={resultHeading}>Imported {stage.file.name}</h4>
        {@render lines(stage.report)}
        {#if stage.report.counts.review > 0}
          {@const review = stage.report.counts.review}
          <div class="actions"><Button label={`Review ${review.toLocaleString()} possible ${review === 1 ? 'duplicate' : 'duplicates'}`} onclick={() => openDuplicates?.()} /></div>
        {/if}
      </div>
    {:else if stage.step === 'error'}
      <InlineNotice message={stage.message} details={stage.details} actionLabel={stage.retry ? 'Import again' : undefined} onaction={stage.retry} />
    {/if}
  </fieldset>
</SettingsSection>

{#if recentFailed || recent.length > 0}
  <SettingsSection title="Recent imports">
    {#if recentFailed}
      <InlineNotice message="Couldn't load recent imports." actionLabel="Retry" onaction={() => void loadRecent()} />
    {/if}
    {#if recent.length > 0}
      <StructuredList ariaLabel="Recent imports" primaryLabel="File" secondaryLabel="Imported" descriptionLabel="Result" statusLabel="Status">
        {#each recent as past (past.id)}
          <StructuredListRow>
            {#snippet primary()}{past.file_name}{/snippet}
            {#snippet secondary()}{formatDateTime(past.created_at)}{/snippet}
            {#snippet description()}
              <!-- Non-breaking spaces keep each number with its word and each dot off the start of a line. -->
              <span class="counts">{reportLines(past.counts, past.left_out).map((line) => line.text.replace(' ', '\u00a0')).join('\u00a0· ')}</span>
            {/snippet}
            {#snippet status()}{past.status === 'interrupted' ? 'Not finished' : 'Complete'}{/snippet}
          </StructuredListRow>
        {/each}
      </StructuredList>
    {/if}
  </SettingsSection>
{/if}

<style>
  .import {
    display: flex;
    flex-direction: column;
    gap: var(--space-5);
    min-width: 0;
    margin: 0;
    padding: 0;
    border: 0;
  }
  .source,
  .report {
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
  .lines {
    display: flex;
    flex-direction: column;
    gap: var(--space-3);
    min-width: 0;
  }
  /* A line with nothing to open sits where the others' titles do, in their type. */
  .lines > p {
    padding: var(--space-2) 0 var(--space-2) calc(14px + var(--space-3));
    font-size: var(--font-size-sm);
    font-weight: var(--font-weight-medium);
  }
  .actions {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-3);
  }
  .working {
    display: flex;
    align-items: center;
    gap: var(--space-3);
  }
  .counts {
    white-space: normal;
    text-wrap: pretty;
  }
  h4,
  p {
    margin: 0;
    overflow-wrap: anywhere;
    text-wrap: pretty;
  }
  h4 {
    font-size: var(--font-size-md);
  }
  ul,
  ol {
    margin: 0;
    padding-left: var(--space-6);
    overflow-wrap: anywhere;
    text-wrap: pretty;
  }
  .note {
    color: var(--text-muted);
    font-size: var(--font-size-sm);
  }
</style>
