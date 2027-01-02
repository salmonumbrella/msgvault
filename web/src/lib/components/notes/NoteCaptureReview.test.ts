import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { describe, expect, it, onTestFinished, vi } from 'vitest';

import type { AttributeDefinition, NoteCapture, NoteCaptureItem, NoteCaptureProposal } from '../../api/generated/models';
import NoteCaptureReview from './NoteCaptureReview.svelte';
import { fakeClient, type Call } from './fixtures.test-support';

const LIST = '/api/v1/people/7/note-captures';
const DECIDE = '/api/v1/note-captures/5/decisions';

const field = (slug: string, label: string, fields: Partial<AttributeDefinition> = {}) =>
  ({ slug, label, value_type: 'text', field_type: 'text', ...fields }) as AttributeDefinition;

function item(id: number, proposal: Partial<NoteCaptureProposal> & { kind: string }, fields: Partial<NoteCaptureItem> = {}): NoteCaptureItem {
  return { id, decision: 'pending', proposal: { quote: `words ${id}`, quote_start: 0, quote_end: 1, ...proposal }, ...fields };
}

const captured = (items: NoteCaptureItem[], fields: Partial<NoteCapture> = {}): NoteCapture =>
  ({ id: 5, person_id: 7, entry_id: 41, status: 'proposed', dropped_count: 0, created_at: '2026-10-13T10:00:00Z', items, ...fields });

const category = item(1, { kind: 'category', value: 'Wine' });
const reminder = item(2, { kind: 'reminder', title: 'Send the photos', due_date: '2026-10-20' });
const birthday = item(3, { kind: 'date', date_kind: 'birthday', month: 5, day: 14, year: 1990 }, { current_value: '--05-15' });
const mention = item(4, { kind: 'mention', value: 'Sam' });

let entries = 100;

/** Opens the dialog on a stored capture; `answer` overrides a request. */
function open(items: NoteCaptureItem[], answer: (call: Call) => Response | Promise<Response> | undefined = () => undefined,
  definitions: AttributeDefinition[] = [], fields: Partial<NoteCapture> = {}) {
  const entryID = ++entries;
  const stored = captured(items, { entry_id: entryID, ...fields });
  const server = fakeClient((call) => answer(call)
    ?? (call.path === LIST ? Response.json({ captures: [stored] }) : undefined)
    ?? (call.path === '/api/v1/people/directory'
      ? Response.json({ people: [{ id: 9, display_name: 'Sam Rivers', organizations: [] }], cadence_presets: [{ list: 'B', days: 90 }] }) : undefined)
    ?? (call.path === '/api/v1/settings/people-inference' ? Response.json({ running_name: 'glm' }) : undefined));
  const props = { client: server.client, personID: 7, entryID, definitions, onClose: vi.fn(), onSaved: vi.fn(), onOpenSettings: vi.fn() };
  const view = render(NoteCaptureReview, props);
  return { ...server, ...props, view, stored };
}

const dialog = () => screen.getByRole('dialog', { name: 'Capture details' });
const button = (name: string | RegExp) => within(dialog()).getByRole<HTMLButtonElement>('button', { name });
const type = (label: string, value: string) => fireEvent.input(within(dialog()).getByLabelText(label, { selector: 'input:not([type="checkbox"])' }), { target: { value } });
const box = (name: string) => within(dialog()).getByRole<HTMLInputElement>('checkbox', { name });
const posts = (calls: Call[]) => calls.filter((call) => call.method === 'POST');
const ready = () => screen.findByText('Ticked details are saved to the profile. The rest are dismissed.');

describe('NoteCaptureReview', () => {
  it('shows proposals grouped and ticked, people unticked', async () => {
    const { calls } = open([category, reminder, birthday, mention,
      item(5, { kind: 'contact_frequency', days: 90 })], undefined, [], { dropped_count: 2 });
    await ready();

    expect(within(dialog()).getAllByRole('heading', { level: 3 }).map((heading) => heading.textContent))
      .toEqual(['Dates', 'Categories', 'Follow-up', 'Stay in touch', 'People mentioned']);
    expect([box('Category').checked, box('Reminder').checked, box('Birthday').checked]).toEqual([true, true, true]);
    expect(box('Sam').checked).toBe(false);
    expect(box('Sam').disabled).toBe(true);
    expect(within(dialog()).getByText('"words 2"')).toBeDefined();
    expect(within(dialog()).getByText('Replaces "May 15"')).toBeDefined();
    expect(await within(dialog()).findByText('List B')).toBeDefined();
    expect(within(dialog()).getByText("2 suggestions were left out because they didn't match the note or fit the profile.")).toBeDefined();
    expect(button('Save selected (4)').disabled).toBe(false);
    expect(posts(calls)).toEqual([]);
  });

  it.each([
    { saved: 'a birthday in the proposed month and day', proposal: { kind: 'date', date_kind: 'birthday', month: 5, day: 14 }, current: '1990-05-14', line: undefined },
    { saved: 'two birthdays', proposal: birthday.proposal, current: '--05-15, --06-01', line: 'Replaces "May 15, Jun 1"' },
    { saved: 'an interval', proposal: { kind: 'contact_frequency', days: 90 }, current: '30', line: 'Replaces "Every 30 days"' },
    { saved: 'a value of an unknown field', proposal: { kind: 'attribute', slug: 'health', value: 'Nut allergy' }, current: 'Private words', line: 'Replaces a hidden value' },
  ])('says what replaces $saved', async ({ proposal, current, line }) => {
    open([item(1, proposal, { current_value: current })]);
    await ready();

    expect(within(dialog()).queryByText(/^Replaces/)?.textContent).toBe(line);
  });

  it('sends one request with the rejected category and the edited reminder date', async () => {
    const known = item(5, { kind: 'contact_frequency', days: 90 });
    const saved = captured([
      { ...category, decision: 'rejected' },
      { ...reminder, decision: 'accepted', outcome: 'saved', proposal: { ...reminder.proposal, due_date: '2026-10-22' } },
      { ...known, decision: 'accepted', outcome: 'already_present' },
    ], { status: 'reviewed' });
    const { calls, onSaved, onClose } = open([category, reminder, known], (call) => call.path === DECIDE ? Response.json(saved) : undefined);
    await ready();

    await fireEvent.click(box('Category'));
    await fireEvent.click(button(/^Reminder due date/));
    await fireEvent.click(await screen.findByRole('gridcell', { name: 'Thursday, October 22, 2026' }));
    await fireEvent.click(button('Save selected (2)'));

    expect(await screen.findByText('1 saved, 1 already on the profile, 1 dismissed.')).toBeDefined();
    expect(within(dialog()).getByText('Send the photos · Oct 22, 2026')).toBeDefined();
    expect(posts(calls).map((call) => [call.path, call.body])).toEqual([[DECIDE, { decisions: [
      { item_id: 1, accept: false },
      { item_id: 2, accept: true, proposal: { ...reminder.proposal, due_date: '2026-10-22' } },
      { item_id: 5, accept: true },
    ] }]]);
    expect(onSaved).toHaveBeenCalledOnce();
    await fireEvent.click(button('Done'));
    expect(onClose).toHaveBeenCalledOnce();
  });

  it('sends an edited birthday without a year, a corrected date label and a picked person, and hides a sensitive value', async () => {
    const health = item(5, { kind: 'attribute', slug: 'health', value: 'Nut allergy' }, { current_value: 'Private words' });
    const anniversary = item(6, { kind: 'date', date_kind: 'anniversary', date_label: 'Wedding', month: 6, day: 2 });
    const { calls } = open([birthday, mention, health, anniversary], undefined, [field('health', 'Health', { is_sensitive: true })]);
    await ready();

    expect(within(dialog()).getByText('Replaces a hidden value')).toBeDefined();
    expect(dialog().textContent).not.toContain('Private words');
    await type('Birthday year', '');
    await type('Anniversary label', 'Engagement');
    await fireEvent.click(button(/Who is Sam\?/));
    await fireEvent.mouseDown(await screen.findByRole('option', { name: /Sam Rivers/ }));
    expect(box('Sam').checked).toBe(true);
    await fireEvent.click(button('Save selected (4)'));

    await waitFor(() => expect(posts(calls)).toHaveLength(1));
    const { year: _year, ...yearless } = birthday.proposal;
    expect(posts(calls)[0]!.body).toEqual({ decisions: [
      { item_id: 3, accept: true, proposal: yearless }, { item_id: 4, accept: true, person_id: 9 }, { item_id: 5, accept: true },
      { item_id: 6, accept: true, proposal: { ...anniversary.proposal, date_label: 'Engagement' } },
    ] });
  });

  it.each([
    { fields: { value_type: 'text', options: { choices: [{ value: 'a', label: 'Red' }] } }, value: 'a', shows: 'SELECT', text: 'Red' },
    { fields: { value_type: 'boolean' }, value: 'true', shows: 'SELECT', text: 'Yes' },
    { fields: { value_type: 'integer', options: { unit: 'cm' } }, value: '180', shows: 'INPUT', text: 'cm' },
    { fields: { value_type: 'date' }, value: '2026-10-13', shows: 'BUTTON', text: 'Oct 13, 2026' },
    { fields: { field_type: 'textarea' }, value: 'Long words', shows: 'TEXTAREA', text: '' },
    { fields: { value_type: 'timestamp' }, value: '2026-08-28T14:30:45Z', shows: 'INPUT', text: '' },
    { fields: {}, value: 'Short words', shows: 'INPUT', text: '' },
  ])('edits a $fields.value_type $fields.field_type field', async ({ fields, value, shows, text }) => {
    open([item(1, { kind: 'attribute', slug: 'x', value })], undefined, [field('x', 'Trait', fields as Partial<AttributeDefinition>)]);
    await ready();

    const controls = [...dialog().querySelectorAll('.proposal :is(select, input, textarea, button)')];
    expect(controls[0]!.tagName).toBe(shows);
    expect(dialog().textContent).toContain(text);
  });

  it.each([
    { proposal: { kind: 'attribute', slug: 'x', value: 'ab' }, label: 'Trait', typed: ' ', error: 'Enter a value.' },
    { proposal: { kind: 'attribute', slug: 'x', value: 'ab' }, label: 'Trait', typed: 'abcd', error: 'Use 3 characters or fewer.' },
    { proposal: { kind: 'attribute', slug: 'at', value: '2026-08-28T14:30:45Z' }, label: 'Seen', typed: 'soon', error: 'Enter a time like 2026-08-28T14:30:45Z.' },
    { proposal: birthday.proposal, label: 'Birthday day', typed: '', error: 'Enter a day.' },
    { proposal: birthday.proposal, label: 'Birthday day', typed: '32', error: 'This date does not exist. Check the month and day.' },
    { proposal: birthday.proposal, label: 'Birthday year', typed: '10000', error: 'Year must be between 0001 and 9999.' },
    { proposal: category.proposal, label: 'Category', typed: '', error: 'Enter a category.' },
    { proposal: reminder.proposal, label: 'Reminder title', typed: '', error: 'Enter a title.' },
    { proposal: reminder.proposal, label: 'Reminder title', typed: 'a'.repeat(501), error: 'Use 500 characters or fewer.' },
    { proposal: { kind: 'contact_frequency', days: 90 }, label: 'Stay in touch', typed: '3661', error: 'Enter 1 to 3660 days.' },
  ])('refuses "$error"', async ({ proposal, label, typed, error }) => {
    open([item(1, proposal)], undefined, [field('x', 'Trait', { options: { max_length: 3 } }), field('at', 'Seen', { value_type: 'timestamp' })]);
    await ready();

    await type(label, typed);

    expect(within(dialog()).getByText(error)).toBeDefined();
    expect(button('Save selected (1)').disabled).toBe(true);
  });

  it('shows the steps for a missing note permission and links to Settings', async () => {
    const steps = 'Run msgvault person provider set <name> --source authored_note --yes.';
    const { onOpenSettings, onClose } = open([], (call) => call.path === LIST ? Response.json({ captures: [] })
      : call.method === 'POST' ? Response.json({ error: 'note_capture_source_not_allowed', message: steps }, { status: 409 }) : undefined);

    expect(await screen.findByText("Your provider isn't allowed to read notes yet.")).toBeDefined();
    expect(within(dialog()).getByText(steps)).toBeDefined();
    expect(within(dialog()).getByText('--allow-sensitive')).toBeDefined();
    expect(dialog().textContent).toContain('Or add a new provider in Settings with Your notes and Allow sensitive content ticked.');
    await fireEvent.click(button('Open Settings'));
    expect(onClose).toHaveBeenCalledOnce();
    expect(onOpenSettings).toHaveBeenCalledWith('people_catalog');
  });

  it.each([
    { code: 'note_capture_not_configured', message: 'Check a provider.', words: 'No people provider is ready to read notes.', action: 'Open Settings' },
    { code: 'note_capture_policy_refused', message: 'can not read: shorten the note', words: "Your provider can't read this note.", action: 'Open Settings' },
    { code: 'note_capture_budget_exhausted', message: 'No.', words: 'This would go over your people budget. Raise it or try again tomorrow.' },
    { code: 'note_capture_provider_failed', message: 'No.', words: "The provider couldn't read this note. The attempt may count toward your budget.", action: 'Read again' },
    { code: 'note_capture_entry_mismatch', message: 'No.', words: 'The note changed, or is no longer linked to this person.', action: 'Read again' },
    { code: 'note_capture_not_found', message: 'No.', words: 'This note no longer exists.' },
    { code: 'note_capture_failed', message: 'Broken.', words: "Couldn't read this note.", action: 'Read again' },
  ])('words a read refused with $code', async ({ code, message, words, action }) => {
    open([], (call) => call.path === LIST ? Response.json({ captures: [] })
      : call.method === 'POST' ? Response.json({ error: code, message }, { status: 409 }) : undefined);

    expect(await screen.findByText(words)).toBeDefined();
    if (action) expect(button(action)).toBeDefined();
    if (code === 'note_capture_policy_refused') expect(within(dialog()).getByText('Shorten the note.')).toBeDefined();
  });

  it.each([
    { status: 400, code: 'bad_request', words: "A value doesn't fit its field. Nothing was saved.", refreshes: 0 },
    { status: 404, code: 'note_capture_not_found', words: 'The note or a person you picked no longer exists. Nothing was saved.', refreshes: 0 },
    { status: 500, code: 'note_capture_failed', words: "Couldn't finish saving. Rows marked Saved are on the profile.", refreshes: 1 },
  ])('words a save refused with $status', async ({ status, code, words, refreshes }) => {
    const { onSaved } = open([category], (call) => call.path === DECIDE ? Response.json({ error: code, message: 'Why.' }, { status }) : undefined);
    await ready();

    await fireEvent.click(button('Save selected (1)'));

    expect(await screen.findByText(words)).toBeDefined();
    // A failure that may have saved rows lists the capture again before it refreshes.
    await waitFor(() => expect(onSaved).toHaveBeenCalledTimes(refreshes));
  });

  it('scrolls to why a save failed', async () => {
    const original = Element.prototype.scrollIntoView;
    const scroll = vi.fn();
    Element.prototype.scrollIntoView = scroll;
    onTestFinished(() => { Element.prototype.scrollIntoView = original; });
    open([category], (call) => call.path === DECIDE ? Response.json({ error: 'bad_request', message: 'Why.' }, { status: 400 }) : undefined);
    await ready();

    await fireEvent.click(button('Save selected (1)'));

    await waitFor(() => expect(scroll).toHaveBeenCalled());
    expect((scroll.mock.contexts.at(-1) as HTMLElement).textContent).toContain("A value doesn't fit its field.");
  });

  it('finds an undecided capture past the history limit, and shows what a save that failed halfway did', async () => {
    let failed = false;
    const { calls, entryID } = open([category, reminder], (call) => {
      if (call.path === DECIDE) { failed = true; return Promise.reject(new TypeError('connection lost')); }
      // Only the proposed list still holds it.
      if (call.path === LIST && call.query.status !== 'proposed') return Response.json({ captures: [] });
      if (!failed || call.path !== LIST) return undefined;
      return Response.json({ captures: [captured([{ ...category, decision: 'accepted', outcome: 'saved' }, reminder], { entry_id: entryID })] });
    });
    await ready();
    await type('Reminder title', 'Send them all');

    await fireEvent.click(button('Save selected (2)'));

    expect(await within(dialog()).findByText('Saved')).toBeDefined();
    expect(within(dialog()).getByLabelText<HTMLInputElement>('Reminder title').value).toBe('Send them all');
    expect(button('Save selected (1)')).toBeDefined();
    expect(posts(calls)).toHaveLength(1);
  });

  it('shows the name in the note for a mention another reviewer decided first', async () => {
    const saved = captured([{ ...mention, decision: 'accepted', outcome: 'saved', applied_ref: 'person:10' }], { status: 'reviewed' });
    open([mention], (call) => call.path === DECIDE ? Response.json(saved) : undefined);
    await ready();
    await fireEvent.click(button(/Who is Sam\?/));
    await fireEvent.mouseDown(await screen.findByRole('option', { name: /Sam Rivers/ }));

    await fireEvent.click(button('Save selected (1)'));

    expect(await within(dialog()).findByText('Saved')).toBeDefined();
    expect(within(dialog()).getAllByText('Sam')).toHaveLength(1);
    expect(within(dialog()).queryByText('Sam Rivers')).toBeNull();
  });

  it('says a row changed since the note was read, and reads again', async () => {
    const outcome = captured([{ ...birthday, decision: 'failed', outcome: 'changed_since_capture' }], { status: 'reviewed' });
    const { calls } = open([birthday], (call) => call.path === DECIDE ? Response.json(outcome)
      : call.method === 'POST' ? Response.json(captured([category], { id: 6 })) : undefined);
    await ready();
    await fireEvent.click(button('Save selected (1)'));

    expect(await screen.findByText('Changed since the note was read. Not saved.')).toBeDefined();
    expect(within(dialog()).getByText('1 not saved.')).toBeDefined();
    await fireEvent.click(button('Read again'));
    await ready();
    expect(box('Category').checked).toBe(true);
    expect(posts(calls)).toHaveLength(2);
  });

  it('says a stored capture is still being read, and lists again on request', async () => {
    let running = true;
    const { calls, entryID } = open([], (call) => {
      if (call.path !== LIST) return undefined;
      return Response.json({ captures: [captured(running ? [] : [category], { entry_id: entryID, status: running ? 'running' : 'proposed' })] });
    });
    expect(await screen.findByText('This note is still being read.')).toBeDefined();

    running = false;
    await fireEvent.click(button('Check again'));

    await ready();
    expect(posts(calls)).toEqual([]);
  });

  it('never starts a read when the list fails', async () => {
    const { calls } = open([], (call) => call.path === LIST ? Response.json({ error: 'unavailable' }, { status: 503 }) : undefined);

    expect(await screen.findByText("Couldn't check for saved suggestions.")).toBeDefined();
    expect(button('Retry')).toBeDefined();
    expect(posts(calls)).toEqual([]);
  });

  it('joins a read under way when the dialog reopens', async () => {
    let release!: (response: Response) => void;
    const held = new Promise<Response>((resolve) => release = resolve);
    const { calls, view, client, entryID } = open([], (call) => call.path === LIST ? Response.json({ captures: [] })
      : call.method === 'POST' ? held : undefined);
    expect(await screen.findByText('Reading your note with glm…')).toBeDefined();
    expect(within(dialog()).getByText(/You can close this, but keep the page open\. Until it's done, msgvault can't save other changes\./)).toBeDefined();
    view.unmount();

    render(NoteCaptureReview, { client, personID: 7, entryID, definitions: [], onClose: vi.fn(), onSaved: vi.fn() });
    release(Response.json(captured([], { entry_id: entryID, status: 'reviewed' })));

    expect(await screen.findByText('No details found in this note.')).toBeDefined();
    expect(button('Done')).toBeDefined();
    expect(posts(calls)).toHaveLength(1);
  });
});
