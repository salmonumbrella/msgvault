import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { expect, it, vi } from 'vitest';
import { createAPIClient } from '../../api/client';
import { point } from '../../people/person-header-fixtures.test-support';
import { postalAddress } from '../../directory/entity-fixtures.test-support';
import { DirectoryProfileController } from '../../directory/profile-controller.svelte';
import type { AttributeDefinition } from '../../api/generated/models';
import type { DirectoryReadBundle } from '../../directory/models';
import PersonFields from './PersonFields.svelte';
import { labelPatch, primaryPatch } from '../../people/person-field-groups';
import { emptyProfile } from '../../directory/profile-fixtures.test-support';

const when = '2026-08-01T00:00:00Z';
const person = { id: 7, revision: 1, display_name: 'Example Person', participant_ids: [], vcard_uid: 'example-7', created_at: when, updated_at: when };
const envelope = { id: 11, ordinal: 2, source: 'user', created_at: when, updated_at: when, vcard: {} };
function profile() { return emptyProfile(person); }
async function choose(value: string, action: string) {
  await fireEvent.click(screen.getByRole('button', { name: `Actions for ${value}` }));
  await fireEvent.click(screen.getByRole('menuitem', { name: action }));
}
function harness(initial = profile(), options: { fail?: boolean; wait?: Promise<void>; bundle?: Partial<DirectoryReadBundle> } = {}) {
  let stored = initial;
  const writes: Request[] = [];
  const client = createAPIClient(async (input) => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    if (request.method === 'PATCH') {
      writes.push(request.clone()); await options.wait;
      if (options.fail) return Response.json({ error: 'person_revision_conflict', message: 'Profile changed elsewhere' }, { status: 409 });
      const body = await request.json();
      if (body.contact_points) stored = { ...stored, contact_points: (body.contact_points.add ?? []).map((point: object, index: number) => ({ ...point, person_id: 7, envelope: { ...envelope, id: 12 + index } })) };
      return Response.json(stored, { headers: { ETag: '"person-7-r2"' } });
    }
    if (path.endsWith('/profile')) return Response.json(stored, { headers: { ETag: '"person-7-r2"' } });
    if (path.endsWith('/attributes')) return Response.json({ person_id: 7, attributes: [] });
    if (path.endsWith('/attribute-definitions')) return Response.json({ definitions: [] });
    if (path.endsWith('/contact-state')) return Response.json({ person_id: 7, cadence_status: 'unknown', interaction_count: 0, computed_at: when, stale: false });
    return Response.json(person, { headers: { ETag: '"person-7-r2"' } });
  });
  const controller = new DirectoryProfileController(client, 7, { person, structuredProfile: initial, attributes: { person_id: 7, attributes: [] }, etags: { person: '"person-7-r1"', structuredProfile: '"person-7-r1"' }, errors: {}, ...options.bundle });
  const view = render(PersonFields, { controller });
  return { controller, writes, view };
}

it('keeps a conflicted structured editor available when Cancel is clicked during reload', async () => {
  let releaseReload!: (response: Response) => void;
  const pendingReload = new Promise<Response>(resolve => releaseReload = resolve);
  const initial = profile();
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    if (request.method === 'PATCH') return Response.json({ error: 'person_revision_conflict', message: 'Profile changed elsewhere' }, { status: 409 });
    if (path.endsWith('/profile')) return pendingReload;
    if (path.endsWith('/attributes')) return Response.json({ person_id: 7, attributes: [] });
    if (path.endsWith('/attribute-definitions')) return Response.json({ definitions: [] });
    if (path.endsWith('/contact-state')) return Response.json({ person_id: 7, cadence_status: 'unknown', interaction_count: 0, computed_at: when, stale: false });
    return Response.json(person, { headers: { ETag: '"person-7-r1"' } });
  });
  const controller = new DirectoryProfileController(client, 7, { person, structuredProfile: initial, attributes: { person_id: 7, attributes: [] }, etags: { person: '"person-7-r1"', structuredProfile: '"profile-7-r1"' }, errors: {} });
  const view = render(PersonFields, { controller });
  try {
    await fireEvent.click(screen.getByRole('button', { name: 'Add phone' }));
    await fireEvent.input(screen.getByRole('textbox', { name: 'Contact value' }), { target: { value: '+12025550123' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Save contact point' }));
    await screen.findByRole('button', { name: 'Reload profile' });
    await fireEvent.click(screen.getByRole('button', { name: 'Reload profile' }));
    const cancel = screen.getByRole('button', { name: /^Cancel$/ });
    await fireEvent.click(cancel);
    expect(screen.getByDisplayValue('+12025550123')).toBeDefined();
  } finally { releaseReload(Response.json({ message: 'Profile unavailable' }, { status: 503 })); view.unmount(); controller.destroy(); }
});

it('identifies row actions and confirmations by value and service scope', async () => {
  const initial = profile();
  initial.contact_points = [
    ...['first@example.com', 'second@example.com'].map((value, index) => ({ person_id: 7, identity_key: `email-${index}`, address_kind: 'email', original_value: value, normalized_value: value, normalization: 'email', normalization_version: 1, envelope: { ...envelope, id: 20 + index, ordinal: index } })),
    ...['T-WORK', 'T-PERSONAL'].map((scope, index) => ({ person_id: 7, identity_key: `slack-${index}`, address_kind: 'username', original_value: 'example', normalized_value: 'example', service_slug: 'slack', scope_kind: 'workspace', scope_value: scope, normalization: 'casefold', normalization_version: 1, envelope: { ...envelope, id: 40 + index, ordinal: index } })),
    ...['+12025550123', '+12025550124'].map((value, index) => ({ person_id: 7, identity_key: `phone-${index}`, address_kind: 'phone', original_value: value, normalized_value: value, normalization: 'phone', normalization_version: 1, envelope: { ...envelope, id: 30 + index, ordinal: index } })),
  ];
  const note = { id: 8, universal_id: '00000000-0000-4000-8000-000000000008', slug: 'note', label: 'Note', value_type: 'text', field_type: 'text', cardinality: 'multi', object_type: 'person', display_order: 1, ownership: 'user', is_active: true, api_mutable: true, ui_editable: true, ui_creatable: true, is_sensitive: false, revision: 1 } as AttributeDefinition;
  const values = (definition: AttributeDefinition, texts: string[]) => texts.map((text, ordinal) => ({ id: definition.id * 10 + ordinal, person_id: 7, definition_id: definition.id, definition_slug: definition.slug, ordinal, value: { type: 'text' as const, text }, active_from: when, created_at: when, source: 'user' }));
  const { controller, view } = harness(initial, { bundle: { definitions: { definitions: [note] }, attributes: { person_id: 7, attributes: [{ definition: note, current: values(note, ['First note', 'Second note']), history: [] }] } } });
  try {
    for (const label of ['Email: first@example.com', 'Email: second@example.com', 'Username: example · slack · workspace · T-WORK', 'Username: example · slack · workspace · T-PERSONAL', 'Phone: +12025550123', 'Phone: +12025550124', 'Note: First note', 'Note: Second note']) {
      expect(screen.getByRole('button', { name: `Edit ${label}` })).toBeDefined();
      // A text field's several values are chips with their own remove button.
      if (label.startsWith('Note:')) await fireEvent.click(screen.getByRole('button', { name: `Remove ${label}` }));
      else await choose(label, 'Remove');
      const confirmation = screen.getByRole('group', { name: `Confirm removing ${label}` });
      expect(confirmation.textContent).toContain(label);
      await fireEvent.click(within(confirmation).getByRole('button', { name: 'Cancel' }));
    }
  } finally { view.unmount(); controller.destroy(); }
});

it('copies a contact value and labels the row that edits it', async () => {
  const initial = profile();
  initial.contact_points = [{ person_id: 7, identity_key: 'email-0', address_kind: 'email', original_value: 'first@example.com', normalized_value: 'first@example.com', normalization: 'email', normalization_version: 1, envelope }];
  const writeText = vi.fn(async () => undefined);
  const originalClipboard = navigator.clipboard;
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } });
  const { controller, view } = harness(initial);
  try {
    const row = screen.getByRole('button', { name: 'Edit Email: first@example.com' }).closest('.detail-row') as HTMLElement;
    const hint = within(row).getByText('Edit');
    expect(hint.getAttribute('aria-hidden')).toBe('true');
    await fireEvent.click(screen.getByRole('button', { name: 'Copy first@example.com' }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith('first@example.com'));
    expect(screen.queryByRole('button', { name: 'Save contact point' })).toBeNull();
  } finally { Object.defineProperty(navigator, 'clipboard', { configurable: true, value: originalClipboard }); view.unmount(); controller.destroy(); }
});

it('blocks attribute additions after a failed read and routes Retry to the profile controller', async () => {
  const definition = { id: 8, universal_id: '00000000-0000-4000-8000-000000000008', slug: 'note', label: 'Note', value_type: 'text', field_type: 'text', cardinality: 'single', object_type: 'person', display_order: 1, ownership: 'user', is_active: true, api_mutable: true, ui_editable: true, ui_creatable: true, is_sensitive: false, revision: 1 } as AttributeDefinition;
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    if (path.endsWith('/attributes')) return Response.json({ message: 'Attributes unavailable' }, { status: 503 });
    if (path.endsWith('/attribute-definitions')) return Response.json({ definitions: [definition] });
    if (path.endsWith('/profile')) return Response.json(profile(), { headers: { ETag: '"profile-7-r1"' } });
    if (path.endsWith('/contact-state')) return Response.json({ person_id: 7, interaction_count: 0, cadence_status: 'unknown', computed_at: when, stale: false });
    if (path === '/api/v1/people/7') return Response.json(person, { headers: { ETag: '"person-7-r1"' } });
    throw new Error(`unexpected ${request.method} ${path}`);
  });
  const controller = new DirectoryProfileController(client, 7, { person, structuredProfile: profile(), attributes: { person_id: 7, attributes: [] }, definitions: { definitions: [definition] }, etags: { person: '"person-7-r1"', structuredProfile: '"profile-7-r1"' }, errors: {} });
  await controller.reload();
  const view = render(PersonFields, { controller });
  try {
    const reload = vi.spyOn(controller, 'reload');
    const alert = screen.getByRole('alert');
    expect(alert.textContent).toContain("Couldn't load field values.");
    // The server's message waits in the notice's Details.
    expect(view.container.querySelector('details pre')?.textContent).toBe('Attributes unavailable');
    await fireEvent.click(screen.getByRole('button', { name: 'More fields' }));
    expect((await screen.findByRole('menuitem', { name: 'Note' })).getAttribute('aria-disabled')).toBe('true');
    await fireEvent.keyDown(screen.getByRole('menu', { name: 'More fields' }), { key: 'Escape' });
    await fireEvent.click(within(alert).getByRole('button', { name: 'Retry' }));
    expect(reload).toHaveBeenCalledOnce();
    await reload.mock.results[0]!.value;
  } finally { view.unmount(); controller.destroy(); }
});

it.each([false, true])('keeps removal state until its outcome settles (failure=%s)', async fail => {
  const initial = profile();
  initial.contact_points = [{ person_id: 7, identity_key: 'old-email-key', address_kind: 'email', original_value: 'old@example.com', normalized_value: 'old@example.com', normalization: 'email', normalization_version: 1, envelope }];
  let finish!: () => void;
  const { controller, view, writes } = harness(initial, { fail, wait: new Promise<void>(resolve => { finish = resolve; }) });
  try {
    await choose('Email: old@example.com', 'Remove');
    expect(writes).toHaveLength(0);
    await fireEvent.click(screen.getByRole('button', { name: 'Remove' }));
    if (!fail) {
      expect(screen.getByText('old@example.com')).toBeDefined();
      expect(screen.getByRole('button', { name: 'Add phone' })).toHaveProperty('disabled', true);
    }
    await act(() => finish());
    if (fail) {
      expect(await screen.findByRole('button', { name: 'Reload' })).toBeDefined();
      expect(screen.getByRole('group', { name: 'Confirm removing Email: old@example.com' })).toBeDefined();
      expect(screen.getByText('old@example.com')).toBeDefined();
    } else {
      await waitFor(() => expect(screen.queryByText('old@example.com')).toBeNull());
      await expect(writes[0]!.json()).resolves.toEqual({ contact_points: { supersede: [11] } });
    }
  } finally { view.unmount(); controller.destroy(); }
});

it('gates media actions on available data', async () => {
  const initial = profile();
  initial.media = [{ person_id: 7, media_kind: 'photo', original_value: 'Portrait', uri: 'https://example.com/photo.png', has_data: false, envelope }, { person_id: 7, media_kind: 'logo', original_value: 'Stored logo', has_data: true, content_hash: 'a'.repeat(64), envelope: { ...envelope, id: 12 } }];
  const { view, controller } = harness(initial);
  try {
    expect(screen.getByText('Portrait')).toBeDefined();
    expect(screen.getByText('Stored logo')).toBeDefined();
    expect(screen.getByRole('button', { name: 'Edit Photo: Portrait' })).toBeDefined();
    expect(screen.queryByRole('button', { name: 'Edit Logo: Stored logo' })).toBeNull();
    await fireEvent.click(screen.getByRole('button', { name: 'Actions for Logo: Stored logo' }));
    expect(screen.getByRole('menuitem', { name: 'Remove' }).getAttribute('aria-disabled')).toBeNull();
  } finally { view.unmount(); controller.destroy(); }
});

it('opens a new address from its group and lets the owner cancel without writing', async () => {
  const initial = profile();
  initial.addresses = [postalAddress()];
  const { view, controller, writes } = harness(initial);
  try {
    await fireEvent.click(screen.getByRole('button', { name: 'Add address' }));
    const street = screen.getByLabelText('Street address');
    expect(street).toHaveProperty('value', '');
    await fireEvent.input(street, { target: { value: '12 Maple Ave' } });
    expect(screen.getByText(/Possible duplicate of a saved address: 12 Maple Ave/)).toBeDefined();
    await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByLabelText('Street address')).toBeNull();
    expect(writes).toHaveLength(0);
  } finally { view.unmount(); controller.destroy(); }
});

it('displays every structured address component before its original street value', () => {
  const initial = profile();
  initial.addresses = [{ person_id: 7, address_kind: 'postal', original_value: '1 Example Street', street_address: '1 Example Street', post_office_box: 'PO Box 7', extended_address: 'Suite 2', extended_components: 'Building C', locality: 'Example City', region: 'CA', postal_code: '90001', country_name: 'United States', envelope }];
  const { view, controller } = harness(initial);
  try {
    expect(screen.getByText('PO Box 7, Suite 2, 1 Example Street, Example City, CA, 90001, United States, Building C')).toBeDefined();
  } finally { view.unmount(); controller.destroy(); }
});

async function refreshOpenField(refreshed: Partial<AttributeDefinition>, cardinality: 'single' | 'multi' = 'single', extraValues: string[] = []) {
  const definition = { id: 8, universal_id: '00000000-0000-4000-8000-000000000008', slug: 'note', label: 'Note', value_type: 'text', field_type: 'text', cardinality, object_type: 'person', display_order: 1, ownership: 'user', is_active: true, api_mutable: true, ui_editable: true, ui_creatable: true, is_sensitive: false, revision: 1 } as AttributeDefinition;
  const value = { id: 41, person_id: 7, definition_id: 8, definition_slug: 'note', ordinal: 0, value: { type: 'text' as const, text: 'Private example' }, active_from: when, created_at: when, source: 'user' };
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    if (path === '/api/v1/people/7/attributes/note' && request.method === 'PUT') return Response.json({ message: 'Unable to save field.' }, { status: 503 });
    if (path === '/api/v1/attribute-definitions') return Response.json({ definitions: [{ ...definition, revision: 2, ...refreshed }] });
    throw new Error(`unexpected ${request.method} ${path}`);
  });
  const controller = new DirectoryProfileController(client, 7, { person, structuredProfile: profile(), definitions: { definitions: [definition] }, attributes: { person_id: 7, attributes: [{ definition, current: [value, ...extraValues.map((text, index) => ({ ...value, id: 42 + index, ordinal: index + 1, value: { type: 'text' as const, text } }))], history: [] }] }, etags: {}, errors: {} });
  const view = render(PersonFields, { controller });
  try {
    await fireEvent.click(screen.getByRole('button', { name: 'Edit Note: Private example' }));
    await fireEvent.input(screen.getByRole('textbox', { name: 'Note' }), { target: { value: 'Unsaved local note' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(controller.draft?.kind).toBe('setAttribute'));
    await act(() => controller.reloadDefinitions());
    return { controller, view };
  } catch (error) { view.unmount(); controller.destroy(); throw error; }
}

it.each([
  { name: 'rename keeps the draft', refreshed: { label: 'Renamed note' }, cardinality: 'single' as const, extraValues: [], drafts: 1, draftKind: 'setAttribute', editable: ['Edit Renamed note: Private example'], uneditable: [], removals: [], hidden: [], showButtons: [], reveals: [] },
  { name: 'inactive field closes the draft', refreshed: { label: 'Private note', is_active: false }, cardinality: 'single' as const, extraValues: [], drafts: 0, draftKind: undefined, editable: [], uneditable: ['Edit Private note: Private example'], removals: [{ name: 'Private note: Private example', disabled: false }], hidden: [], showButtons: [], reveals: [] },
  { name: 'sensitive field closes the draft and conceals values until revealed', refreshed: { label: 'Private note', is_sensitive: true }, cardinality: 'multi' as const, extraValues: ['Second private example'], drafts: 0, draftKind: undefined, editable: [], uneditable: ['Edit Private note: value 1'], removals: [{ name: 'Private note: value 1', disabled: true }, { name: 'Private note: value 2', disabled: true }], hidden: ['Private example', 'Second private example'], showButtons: ['Show Private note: value 1', 'Show Private note: value 2'], reveals: [{ name: 'Show Private note: value 1', value: 'Private example' }] },
])('joins refreshed field settings into an open draft: $name', async ({ refreshed, cardinality, extraValues, drafts, draftKind, editable, uneditable, removals, hidden, showButtons, reveals }) => {
  const { controller, view } = await refreshOpenField(refreshed, cardinality, extraValues);
  try {
    expect(screen.queryAllByDisplayValue('Unsaved local note')).toHaveLength(drafts);
    expect(controller.draft?.kind).toBe(draftKind);
    for (const name of editable) expect(screen.getByRole('button', { name })).toHaveProperty('disabled', false);
    for (const name of uneditable) expect(screen.queryByRole('button', { name })).toBeNull();
    for (const { name, disabled } of removals) {
      await fireEvent.click(screen.getByRole('button', { name: `Actions for ${name}` }));
      expect(screen.getByRole('menuitem', { name: 'Remove' }).getAttribute('aria-disabled')).toBe(disabled ? 'true' : null);
      // A hidden value offers no Copy.
      expect(screen.queryByRole('menuitem', { name: 'Copy' }) === null).toBe(disabled);
      await fireEvent.keyDown(screen.getByRole('menu'), { key: 'Escape' });
    }
    for (const text of hidden) expect(screen.queryByText(text)).toBeNull();
    for (const name of showButtons) expect(screen.getByRole('button', { name })).toBeDefined();
    for (const { name, value } of reveals) {
      await fireEvent.click(screen.getByRole('button', { name }));
      expect(screen.getByText(value)).toBeDefined();
    }
  } finally { view.unmount(); controller.destroy(); }
});

it.each([
  ['Website', 'Messaging address', 'Contact value', 'xmpp:example@example.com', 'Save contact point', 'contact_points', 'address_kind', 'impp'],
  ['Nickname', 'Pronunciation', 'First name, said as', 'Arisu', 'Save name', 'names', 'name_kind', 'phonetic'],
])('switches a new %s editor to %s before saving', async (first, next, input, value, save, section, discriminator, kind) => {
  const { controller, view, writes } = harness();
  try {
    await fireEvent.click(screen.getByRole('button', { name: 'More fields' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: first }));
    await fireEvent.click(screen.getByRole('button', { name: 'More fields' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: next }));
    await fireEvent.input(screen.getByRole('textbox', { name: input }), { target: { value } });
    await fireEvent.click(screen.getByRole('button', { name: save }));
    await waitFor(() => expect(writes).toHaveLength(1));
    await expect(writes[0]!.json()).resolves.toMatchObject({ [section]: { add: [{ [discriminator]: kind, original_value: value }] } });
  } finally { view.unmount(); controller.destroy(); }
});

it('orders available additions after values, adds filled kinds from their heading, and refreshes Add birthday', async () => {
  const initial = profile();
  initial.contact_points = [{ person_id: 7, identity_key: 'first-email-key', address_kind: 'email', original_value: 'first@example.com', normalized_value: 'first@example.com', normalization: 'email', normalization_version: 1, envelope }];
  const refreshed = { ...initial, dates: [{ person_id: 7, date_kind: 'birthday', date: { year: 1990, month: 5, day: 6 }, original_value: '1990-05-06', envelope: { ...envelope, id: 30, ordinal: 0 } }] };
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    if (path.endsWith('/profile')) return Response.json(refreshed, { headers: { ETag: '"profile-7-r2"' } });
    if (path.endsWith('/attributes')) return Response.json({ person_id: 7, attributes: [] });
    if (path.endsWith('/attribute-definitions')) return Response.json({ definitions: [] });
    if (path.endsWith('/contact-state')) return Response.json({ person_id: 7, cadence_status: 'unknown', interaction_count: 0, computed_at: when, stale: false });
    if (path === '/api/v1/people/7') return Response.json(person, { headers: { ETag: '"person-7-r1"' } });
    throw new Error(`unexpected ${request.method} ${path}`);
  });
  const controller = new DirectoryProfileController(client, 7, { person, structuredProfile: initial, attributes: { person_id: 7, attributes: [] }, etags: { person: '"person-7-r1"', structuredProfile: '"profile-7-r1"' }, errors: {} });
  const view = render(PersonFields, { controller });
  try {
    const fields = view.container.querySelector('.fields')!;
    const add = fields.querySelector('.add')!;
    expect([...add.querySelectorAll('button')].map(button => button.textContent?.trim())).toEqual(['Add phone', 'Add address', 'Add birthday', 'More fields']);
    expect(fields.lastElementChild).toBe(add);
    // A filled group takes another value from the add control on its heading line, and nowhere else.
    expect(screen.getByRole('button', { name: 'Add email' }).parentElement).toBe(screen.getByRole('heading', { name: 'Email' }).parentElement);
    await fireEvent.click(screen.getByRole('button', { name: 'More fields' }));
    expect(screen.queryByRole('menuitem', { name: 'Email' })).toBeNull();
    await fireEvent.keyDown(screen.getByRole('menu', { name: 'More fields' }), { key: 'Escape' });
    await act(async () => { await controller.reload(); });
    expect(screen.getByText('May 6, 1990')).toBeDefined();
    expect(screen.queryByRole('button', { name: 'Add birthday' })).toBeNull();
  } finally { view.unmount(); controller.destroy(); }
});

it('conceals and discards a sensitive new-value draft when Hide is clicked during a pending save', async () => {
  const definition = { id: 9, universal_id: '00000000-0000-4000-8000-000000000009', slug: 'religion', label: 'Religion', value_type: 'text', field_type: 'text', cardinality: 'single', object_type: 'person', display_order: 1, ownership: 'user', is_active: true, api_mutable: true, ui_editable: true, ui_creatable: true, is_sensitive: true, revision: 1 } as AttributeDefinition;
  let resolveSave!: (response: Response) => void;
  const pendingSave = new Promise<Response>(resolve => { resolveSave = resolve; });
  const writes: Request[] = [];
  const client = createAPIClient(async input => {
    const request = input instanceof Request ? input : new Request(input);
    const path = new URL(request.url).pathname;
    if (path === '/api/v1/attribute-definitions') return Response.json({ definitions: [definition] });
    if (request.method === 'PUT' && path === '/api/v1/people/7/attributes/religion') { writes.push(request.clone()); return pendingSave; }
    throw new Error(`unexpected ${request.method} ${path}`);
  });
  const controller = new DirectoryProfileController(client, 7, { person, structuredProfile: profile(), attributes: { person_id: 7, attributes: [] }, definitions: { definitions: [] }, etags: { person: '"person-7-r1"', structuredProfile: '"profile-7-r1"' }, errors: {} });
  const view = render(PersonFields, { controller });
  try {
    await fireEvent.click(screen.getByRole('button', { name: 'More fields' }));
    await fireEvent.click(await screen.findByRole('menuitem', { name: 'Religion' }));
    await fireEvent.input(await screen.findByRole('textbox', { name: 'Religion' }), { target: { value: 'Private new value' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(screen.getByRole('button', { name: 'Cancel' })).toHaveProperty('disabled', true);
    await fireEvent.click(screen.getByRole('button', { name: 'Hide Religion' }));
    expect(screen.queryByRole('textbox', { name: 'Religion' })).toBeNull();
    expect(view.container.innerHTML).not.toContain('Private new value');
    expect(controller.draft).toBeNull();
  } finally {
    await act(() => resolveSave(Response.json({ message: 'Save unavailable' }, { status: 503 })));
    await waitFor(() => expect(controller.mutationPending).toBe(false));
    view.unmount(); controller.destroy();
  }
});

it('heads each group once, in the card order', () => {
  const initial = profile();
  initial.contact_points = [point('url', 'https://example.com'), point('phone', '+15550100', undefined, 2), point('email', 'a@example.com', undefined, 3), point('email', 'b@example.com', undefined, 4)];
  initial.addresses = [postalAddress()];
  initial.dates = [{ person_id: 7, date_kind: 'birthday', date: { month: 5, day: 14 }, original_value: '--05-14', envelope: { ...envelope, id: 5 } }];
  const { view, controller } = harness(initial);
  try {
    expect(screen.getAllByRole('heading').map(heading => heading.textContent)).toEqual(['Location', 'Email', 'Phone', 'Dates', 'Website']);
  } finally { view.unmount(); controller.destroy(); }
});

it('disables Add for a hidden sensitive field after a label conflict', async () => {
  const initial = profile();
  initial.contact_points = [{ ...point('phone', '+15550100'), envelope: { ...envelope, type_tokens: ['CELL'] } }];
  const definition = {
    id: 8, universal_id: '00000000-0000-4000-8000-000000000008', slug: 'personality', label: 'Personality',
    value_type: 'text', field_type: 'text', cardinality: 'multi', object_type: 'person', display_order: 1,
    ownership: 'user', is_active: true, api_mutable: true, ui_editable: true, ui_creatable: true, is_sensitive: true, revision: 1,
  } as AttributeDefinition;
  const value = { id: 41, person_id: 7, definition_id: 8, definition_slug: 'personality', ordinal: 0, value: { type: 'text' as const, text: 'Quiet' }, active_from: when, created_at: when, source: 'user' };
  const { view, controller } = harness(initial, { fail: true, bundle: {
    definitions: { definitions: [definition] },
    attributes: { person_id: 7, attributes: [{ definition, current: [value], history: [] }] },
  } });
  try {
    const add = () => screen.getByRole('button', { name: 'Add Personality' });
    expect(add()).toHaveProperty('disabled', false);
    await fireEvent.click(screen.getByRole('button', { name: 'Label for Phone: +15550100: mobile' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: 'Work' }));
    await waitFor(() => expect(controller.conflict?.code).toBe('person_revision_conflict'));
    expect(add()).toHaveProperty('disabled', true);
    expect(screen.queryByText('Quiet')).toBeNull();
  } finally { view.unmount(); controller.destroy(); }
});

it('sets a label from the chip', async () => {
  const initial = profile();
  initial.contact_points = [{ ...point('phone', '+15550100'), envelope: { ...envelope, id: 1, type_tokens: ['CELL'] } }];
  const { view, controller, writes } = harness(initial);
  try {
    const chip = screen.getByRole('button', { name: 'Label for Phone: +15550100: mobile' });
    await fireEvent.click(chip);
    await fireEvent.click(screen.getByRole('menuitem', { name: 'Work' }));
    await waitFor(() => expect(writes).toHaveLength(1));
    await expect(writes[0]!.json()).resolves.toEqual(labelPatch('contact_points', initial.contact_points[0]!, 'work'));
  } finally { view.unmount(); controller.destroy(); }
});

it('makes a later value primary, and offers that on no first value', async () => {
  const initial = profile();
  initial.contact_points = [{ ...point('email', 'first@example.com'), envelope: { ...envelope, id: 1, pref: 1 } }, point('email', 'second@example.com', undefined, 2)];
  const { view, controller, writes } = harness(initial);
  try {
    await fireEvent.click(screen.getByRole('button', { name: 'Actions for Email: first@example.com' }));
    expect(screen.queryByRole('menuitem', { name: 'Make primary' })).toBeNull();
    await fireEvent.keyDown(screen.getByRole('menu'), { key: 'Escape' });
    await choose('Email: second@example.com', 'Make primary');
    await waitFor(() => expect(writes).toHaveLength(1));
    await expect(writes[0]!.json()).resolves.toEqual(primaryPatch('contact_points', initial.contact_points[1]!, initial.contact_points));
  } finally { view.unmount(); controller.destroy(); }
});

it('keeps typed input by blocking label and primary changes while a form is open', async () => {
  const initial = profile();
  initial.contact_points = ['first@example.com', 'second@example.com'].map((value, index) => ({ person_id: 7, identity_key: `email-${index}`, address_kind: 'email', original_value: value, normalized_value: value, normalization: 'email', normalization_version: 1, envelope: { ...envelope, id: 20 + index, ordinal: index } }));
  const { controller, view, writes } = harness(initial);
  try {
    const label = () => screen.getByRole('button', { name: 'Label for Email: second@example.com' });
    await fireEvent.click(screen.getByRole('button', { name: 'Edit Email: first@example.com' }));
    await fireEvent.input(screen.getByRole('textbox', { name: 'Email' }), { target: { value: 'typed@example.com' } });
    expect(label()).toHaveProperty('disabled', true);
    await choose('Email: second@example.com', 'Make primary');
    expect(writes).toHaveLength(0);
    expect(screen.getByRole('textbox', { name: 'Email' })).toHaveProperty('value', 'typed@example.com');
    await fireEvent.keyDown(screen.getByRole('menu'), { key: 'Escape' });
    await fireEvent.click(screen.getByRole('button', { name: /^Cancel$/ }));
    expect(label()).toHaveProperty('disabled', false);
  } finally { view.unmount(); controller.destroy(); }
});

it('copies a value without its label', async () => {
  const initial = profile();
  initial.dates = [{ person_id: 7, date_kind: 'birthday', date: { year: 1990, month: 5, day: 14 }, original_value: '1990-05-14', envelope }];
  const writeText = vi.fn(async () => undefined);
  const originalClipboard = navigator.clipboard;
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } });
  const { controller, view } = harness(initial);
  try {
    await choose('Birthday: May 14, 1990', 'Copy');
    await waitFor(() => expect(writeText).toHaveBeenCalledWith('May 14, 1990'));
  } finally { Object.defineProperty(navigator, 'clipboard', { configurable: true, value: originalClipboard }); view.unmount(); controller.destroy(); }
});

it('counts down to a date within 30 days, except a date of death', () => {
  vi.useFakeTimers({ toFake: ['Date'], now: new Date(2026, 9, 13, 12) });
  const initial = profile();
  initial.dates = [
    { person_id: 7, date_kind: 'birthday', date: { month: 10, day: 28 }, original_value: '--10-28', envelope },
    { person_id: 7, date_kind: 'death', date: { year: 2020, month: 10, day: 14 }, original_value: '2020-10-14', envelope: { ...envelope, id: 12 } },
    { person_id: 7, date_kind: 'anniversary', date: {}, date_text: 'early spring', original_value: 'early spring', envelope: { ...envelope, id: 13 } },
  ];
  const { view, controller } = harness(initial);
  try {
    expect(screen.getByText('in 15d')).toBeDefined();
    expect(screen.queryByText('in 1d')).toBeNull();
    expect(screen.getByText('early spring')).toBeDefined();
  } finally { view.unmount(); controller.destroy(); vi.useRealTimers(); }
});

it('shows the notice when a chip write meets a newer profile', async () => {
  const initial = profile();
  initial.contact_points = [point('email', 'first@example.com')];
  const { view, controller } = harness(initial, { fail: true });
  try {
    await fireEvent.click(screen.getByRole('button', { name: 'Label for Email: first@example.com' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: 'Home' }));
    expect(await screen.findByText('This person changed since you opened it.')).toBeDefined();
    expect(screen.getByRole('button', { name: 'Reload' })).toBeDefined();
  } finally { view.unmount(); controller.destroy(); }
});

it('opens each form where it was asked for', async () => {
  const initial = profile();
  initial.contact_points = [point('email', 'a@example.com'), point('email', 'b@example.com', undefined, 2), point('url', 'https://example.com', undefined, 3)];
  const { view, controller } = harness(initial);
  const form = () => screen.getByRole('form', { name: 'Edit contact points' });
  const group = (name: string) => screen.getByRole('heading', { name }).closest('.group') as HTMLElement;
  const row = (value: string) => screen.getByRole('button', { name: `Edit Email: ${value}` }).closest('.detail-row');
  try {
    await fireEvent.click(screen.getByRole('button', { name: 'Edit Email: a@example.com' }));
    expect(form().previousElementSibling).toBe(row('a@example.com'));
    expect(group('Email').contains(form())).toBe(true);
    await fireEvent.click(screen.getByRole('button', { name: 'Add email' }));
    expect(screen.getAllByRole('form')).toHaveLength(1);
    expect(form().previousElementSibling).toBe(row('b@example.com'));
    // A kind with no group yet opens by the add line.
    await fireEvent.click(screen.getByRole('button', { name: 'Add phone' }));
    expect(screen.getAllByRole('form')).toHaveLength(1);
    expect(form().previousElementSibling).toBe(view.container.querySelector('.add'));
  } finally { view.unmount(); controller.destroy(); }
});

it('leaves out of More fields each kind that has its own Add', async () => {
  const initial = profile();
  initial.contact_points = [point('url', 'https://example.com')];
  initial.dates = [{ person_id: 7, date_kind: 'anniversary', date: { month: 5, day: 14 }, original_value: '--05-14', envelope }];
  initial.categories = [{ person_id: 7, original_value: 'Friend', normalized_value: 'friend', envelope }];
  initial.names = [{ person_id: 7, name_kind: 'nickname', original_value: 'Ex', formatted: 'Ex', is_derived: false, envelope }];
  const field = (id: number, label: string, cardinality: 'single' | 'multi') => ({ id, universal_id: `00000000-0000-4000-8000-00000000000${id}`, slug: label.toLowerCase(), label, value_type: 'text', field_type: 'text', cardinality, object_type: 'person', display_order: id, ownership: 'user', is_active: true, api_mutable: true, ui_editable: true, ui_creatable: true, is_sensitive: false, revision: 1 }) as AttributeDefinition;
  const filled = field(1, 'Hobby', 'multi');
  const empty = field(2, 'Motto', 'single');
  const value = { id: 10, person_id: 7, definition_id: 1, definition_slug: 'hobby', ordinal: 0, value: { type: 'text' as const, text: 'Chess' }, active_from: when, created_at: when, source: 'user' };
  const { view, controller } = harness(initial, { bundle: { definitions: { definitions: [filled, empty] }, attributes: { person_id: 7, attributes: [{ definition: filled, current: [value], history: [] }] } } });
  try {
    for (const name of ['Add website', 'Add date', 'Add category', 'Add nickname', 'Add Hobby', 'Add birthday']) expect(screen.getByRole('button', { name })).toBeDefined();
    await fireEvent.click(screen.getByRole('button', { name: 'More fields' }));
    expect(screen.getAllByRole('menuitem').map((item) => item.textContent?.trim())).toEqual(['Motto', 'Pronunciation', 'Messaging address', 'Social profile', 'Language', 'Calendar', 'Another name', 'Media metadata']);
  } finally { view.unmount(); controller.destroy(); }
});

it.each(['single', 'multi'] as const)('keeps a typed draft when a reload replaces or removes the edited %s value', async (cardinality) => {
  const definition = { id: 8, universal_id: '00000000-0000-4000-8000-000000000008', slug: 'note', label: 'Note', value_type: 'text', field_type: 'text', cardinality, object_type: 'person', display_order: 1, ownership: 'user', is_active: true, api_mutable: true, ui_editable: true, ui_creatable: true, is_sensitive: false, revision: 1 } as AttributeDefinition;
  const value = { id: 41, person_id: 7, definition_id: 8, definition_slug: 'note', ordinal: 0, value: { type: 'text' as const, text: 'First note' }, active_from: when, created_at: when, source: 'user' };
  let current = [value];
  const client = createAPIClient(async input => {
    const path = new URL((input instanceof Request ? input : new Request(input)).url).pathname;
    if (path.endsWith('/profile')) return Response.json(profile(), { headers: { ETag: '"person-7-r2"' } });
    if (path.endsWith('/attributes')) return Response.json({ person_id: 7, attributes: [{ definition, current, history: [] }] });
    if (path.endsWith('/attribute-definitions')) return Response.json({ definitions: [definition] });
    if (path.endsWith('/contact-state')) return Response.json({ person_id: 7, cadence_status: 'unknown', interaction_count: 0, computed_at: when, stale: false });
    return Response.json(person, { headers: { ETag: '"person-7-r2"' } });
  });
  const controller = new DirectoryProfileController(client, 7, { person, structuredProfile: profile(), definitions: { definitions: [definition] }, attributes: { person_id: 7, attributes: [{ definition, current, history: [] }] }, etags: {}, errors: {} });
  const view = render(PersonFields, { controller });
  try {
    await fireEvent.click(screen.getByRole('button', { name: 'Edit Note: First note' }));
    const input = screen.getByRole('textbox', { name: 'Note' });
    await fireEvent.input(input, { target: { value: 'Typed, not saved' } });
    current = [{ ...value, id: 42, value: { type: 'text' as const, text: 'Changed elsewhere' } }];
    await act(async () => { await controller.reload(); });
    expect(screen.getByRole('button', { name: 'Edit Note: Changed elsewhere' })).toBeDefined();
    expect(screen.getByRole('textbox', { name: 'Note' })).toBe(input);
    current = [];
    await act(async () => { await controller.reload(); });
    expect(screen.queryByRole('button', { name: /^Edit Note/ })).toBeNull();
    expect(screen.getByRole('textbox', { name: 'Note' })).toBe(input);
    expect(input).toHaveProperty('value', 'Typed, not saved');
  } finally { view.unmount(); controller.destroy(); }
});
