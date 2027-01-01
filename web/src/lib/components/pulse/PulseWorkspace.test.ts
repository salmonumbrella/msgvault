import { dismissFlash, FlashBanner } from '@kenn-io/kit-ui';
import { fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import { createAPIClient } from '../../api/client';
import type { PersonReminder, PulseResponse } from '../../api/generated/models';
import { overduePerson, personReminder as reminder } from '../../directory/entity-data.test-support';
import PulseWorkspace from './PulseWorkspace.svelte';

const person = (id: number, display_name?: string) => overduePerson(id, display_name, 22);

const birthday = { person_id: 1, display_name: 'Ada', date_kind: 'birthday', on: '2027-01-08', days_until: 7 };
const coverage = { total: 3, no_list: 1, scheduled: 2, overdue: 1, unknown: 0 };
const pulse: PulseResponse = {
  today: '2027-01-01', timezone: 'UTC', stale: false, cadence_coverage: coverage,
  dates: [birthday, { ...birthday, person_id: 2, display_name: 'Bo', on: '2027-01-09', days_until: 8 }],
  people: [person(3)],
};
const firstPage = {
  ...pulse, dates: [], people_next_cursor: 'next+page',
  cadence_coverage: { ...coverage, overdue: 2 },
};

type Reminders = (url: URL, request: Request) => Response | Promise<Response>;

function setup(
  respond: (url: URL) => Response | Promise<Response> = () => Response.json(pulse),
  reminders: Reminders = () => Response.json({ reminders: [] }),
) {
  const requests: Request[] = [];
  const answer = async (request: Request) => {
    const url = new URL(request.url);
    if (url.pathname.startsWith('/api/v1/reminders')) return reminders(url, request);
    requests.push(request);
    return respond(url);
  };
  // Pages share one queue, so a request a test left unanswered must not hold up the next test.
  const ended = new AbortController();
  onTestFinished(() => ended.abort());
  const client = createAPIClient((input) => new Promise((resolve, reject) => {
    const request = input as Request;
    // As fetch does, an aborted request rejects, and one aborted beforehand is never sent.
    for (const signal of [request.signal, ended.signal]) {
      if (signal.aborted) return reject(signal.reason);
      signal.addEventListener('abort', () => reject(signal.reason));
    }
    answer(request).then(resolve, reject);
  }));
  const navigation = {
    onOpenPerson: vi.fn(), onOpenTimeline: vi.fn(), onOpenSources: vi.fn(), onOpenPeople: vi.fn(),
  };
  const view = render(PulseWorkspace, { client, ...navigation });
  return { ...view, ...navigation, client, requests };
}

const button = (name: string | RegExp) => screen.getByRole('button', { name });
const failed = () => Response.json({ error: 'unavailable' }, { status: 503 });

const UPDATING = 'Due dates are being updated, so someone you just contacted may still show.';

const deck = reminder(1, 'Send the deck', '2027-01-01');
const late = reminder(2, 'Return the book', '2026-12-29', { person_name: '' });
const soon = reminder(3, 'Book the room', '2027-01-05');

/** The reminder routes over a list in memory. `fail` names the calls that answer 503. */
function reminderStore(...initial: PersonReminder[]) {
  const rows = new Map(initial.map((row) => [row.id, { ...row }]));
  const writes: [string, unknown][] = [];
  const fail = new Set<string>();
  const queries: string[] = [];
  let gate: Promise<void> | undefined;
  /** Holds the answers to later list reads, as they stood when asked, until the result is called. */
  const hold = () => {
    let release!: () => void;
    gate = new Promise((resolve) => { release = resolve; });
    return () => { gate = undefined; release(); };
  };
  const respond: Reminders = async (url, request) => {
    const [, , , , id, action] = url.pathname.split('/');
    const call = id === undefined ? 'list' : action ?? 'patch';
    const body = request.method === 'GET' ? undefined : await request.text();
    const sent = body ? JSON.parse(body) as { until?: string; snoozed_until?: string | null } : undefined;
    if (call === 'list') queries.push(url.search);
    else writes.push([`${call} ${id}`, sent]);
    if (fail.has(call)) return failed();
    if (call === 'list') {
      const through = url.searchParams.get('due_on_or_before')!;
      const offset = Number(url.searchParams.get('offset') ?? 0);
      if (fail.has(`list from ${offset}`)) return failed();
      const answer = Response.json({ reminders: [...rows.values()]
        .filter((row) => !row.completed_at && row.effective_date <= through)
        .sort((a, b) => a.effective_date.localeCompare(b.effective_date))
        .slice(offset, offset + Number(url.searchParams.get('limit'))) });
      await gate;
      return answer;
    }
    const row = rows.get(Number(id))!;
    if (call === 'complete') row.completed_at = '2027-01-01T09:00:00Z';
    else if (call === 'reopen') delete row.completed_at;
    else {
      const until = call === 'snooze' ? sent!.until : sent!.snoozed_until;
      if (until) row.snoozed_until = until;
      else delete row.snoozed_until;
      row.effective_date = until ?? row.due_date;
    }
    return Response.json(row);
  };
  return { respond, rows, writes, fail, queries, hold };
}

const quiet = { ...pulse, dates: [], people: [], cadence_coverage: { ...coverage, overdue: 0 } };
const rowHit = (title: string) => button(new RegExp(`^Open .*${title},`));
const headings = () => screen.getAllByRole('heading').slice(1).map((h) => h.textContent);

function remind(store: ReturnType<typeof reminderStore>, page: PulseResponse = pulse) {
  render(FlashBanner);
  return setup(() => Response.json(page), store.respond);
}

describe('Pulse workspace', () => {
  afterEach(() => { vi.useRealTimers(); dismissFlash(); });

  it('lists Overdue, Today and This week by the daemon day and opens the person', async () => {
    vi.useFakeTimers({ toFake: ['Date'], now: new Date('2030-06-01T12:00:00Z') });
    const store = reminderStore(soon, deck, late);
    const { onOpenPerson } = remind(store);
    await screen.findByText('Send the deck');
    expect(store.queries).toEqual(['?due_on_or_before=2027-01-08&limit=500']);
    expect(headings()).toEqual(['Up next', 'Overdue', 'Today', 'This week', 'Birthdays and dates', 'Catch up']);
    expect(screen.getByText('Unnamed person · 3 days overdue')).toBeTruthy();
    expect(screen.getByText('Ada Example · Tuesday, Jan 5')).toBeTruthy();
    expect(screen.getByText('1 reminder overdue · 1 reminder due today · 1 person to catch up with · 1 birthday this week')).toBeTruthy();
    // The same words for two people still name two different buttons.
    expect(button('Done: Return the book, Unnamed person')).toBeTruthy();
    expect(button('Snooze: Return the book, Unnamed person')).toBeTruthy();
    await fireEvent.click(button('Open Ada Example, Send the deck, Today'));
    expect(onOpenPerson).toHaveBeenCalledWith(11);
  });

  it('takes a finished reminder away and Undo brings it back with focus', async () => {
    const store = reminderStore(deck);
    remind(store);
    await fireEvent.click(await screen.findByRole('button', { name: 'Done: Send the deck, Ada Example' }));
    await screen.findByText('Marked “Send the deck” done');
    expect(screen.queryByText('Send the deck')).toBeNull();
    expect(screen.queryByRole('heading', { name: 'Today' })).toBeNull();
    await fireEvent.click(button('Undo'));
    await vi.waitFor(() => expect(document.activeElement).toBe(rowHit('Send the deck')));
    expect(store.writes).toEqual([['complete 1', undefined], ['reopen 1', undefined]]);
  });

  it.each([
    ['Tomorrow', '2027-01-02', 'Saturday, Jan 2', 'This week'],
    ['In 3 days', '2027-01-04', 'Monday, Jan 4', 'This week'],
    ['Next week', '2027-01-08', 'Friday, Jan 8', 'This week'],
    ['Next month', '2027-01-31', 'Sunday, Jan 31', null],
  ])('snoozes to %s, and Undo clears the snooze', async (choice, until, day, group) => {
    const store = reminderStore(deck);
    remind(store);
    await fireEvent.click(await screen.findByRole('button', { name: 'Snooze: Send the deck, Ada Example' }));
    await fireEvent.click(await screen.findByRole('menuitem', { name: choice }));
    await screen.findByText(`Snoozed “Send the deck” until ${day}`);
    expect(screen.queryByRole('heading', { name: 'Today' })).toBeNull();
    if (group) expect(screen.getByRole('heading', { name: group })).toBeTruthy();
    else expect(screen.queryByText('Send the deck')).toBeNull();
    await fireEvent.click(button('Undo'));
    await screen.findByRole('heading', { name: 'Today' });
    expect(store.writes).toEqual([['snooze 1', { until }], ['patch 1', { snoozed_until: null }]]);
  });

  it('restores an earlier snooze date on Undo', async () => {
    const store = reminderStore(reminder(1, 'Send the deck', '2026-12-30', { due_date: '2026-12-20', snoozed_until: '2026-12-30' }));
    remind(store);
    await fireEvent.click(await screen.findByRole('button', { name: 'Snooze: Send the deck, Ada Example' }));
    await fireEvent.click(await screen.findByRole('menuitem', { name: 'Tomorrow' }));
    await fireEvent.click(await screen.findByRole('button', { name: 'Undo' }));
    await screen.findByText('Ada Example · 2 days overdue');
    expect(store.writes.at(-1)).toEqual(['patch 1', { snoozed_until: '2026-12-30' }]);
  });

  it.each([
    ['complete', 'Done', 'Could not mark “Send the deck” done'],
    ['snooze', 'Snooze', 'Could not snooze “Send the deck”'],
    ['reopen', 'Undo', 'Could not undo “Send the deck”'],
  ])('says when %s fails and shows the reminder as stored', async (call, action, message) => {
    const store = reminderStore(deck);
    store.fail.add(call);
    remind(store);
    await fireEvent.click(await screen.findByRole('button', { name: `${action === 'Snooze' ? action : 'Done'}: Send the deck, Ada Example` }));
    if (action === 'Snooze') await fireEvent.click(await screen.findByRole('menuitem', { name: 'Tomorrow' }));
    if (action === 'Undo') await fireEvent.click(await screen.findByRole('button', { name: 'Undo' }));
    await screen.findByText(message);
    // Snooze reads before it writes, and every failed write reads after.
    await vi.waitFor(() => expect(store.queries).toHaveLength(action === 'Snooze' ? 3 : 2));
    // A failed Undo leaves the reminder done.
    expect(screen.queryByText('Ada Example · Today') === null).toBe(action === 'Undo');
  });

  it('shows the rest when reminders cannot load, claims nothing and tries again', async () => {
    const store = reminderStore(deck);
    store.fail.add('list');
    remind(store, quiet);
    await screen.findByText('Could not load reminders');
    expect(screen.getByRole('heading', { name: 'Up next' })).toBeTruthy();
    expect(screen.queryByText(/All caught up|Nothing due today/)).toBeNull();
    store.fail.clear();
    await fireEvent.click(button('Try again'));
    await screen.findByText('Send the deck');
    expect(screen.queryByText('Could not load reminders')).toBeNull();
  });

  it('reads every page of reminders, even as rows move up, and shows none when a page fails', async () => {
    const backlog = Array.from({ length: 500 }, (_, i) => reminder(100 + i, `Overdue ${i}`, '2026-12-01'));
    const store = reminderStore(...backlog, deck);
    store.fail.add('list from 450');
    setup(undefined, (url, request) => {
      // Once the pages load, another client finishes a reminder from the first before the second is read.
      if (url.searchParams.has('offset') && !store.fail.size) store.rows.get(100)!.completed_at = '2027-01-01T09:00:00Z';
      return store.respond(url, request);
    });
    await screen.findByText('Could not load reminders');
    expect(screen.queryByText('Overdue 0')).toBeNull();
    store.fail.clear();
    await fireEvent.click(screen.getByText('Try again'));
    await screen.findByText('Send the deck');
    expect(screen.getByText(/^500 reminders overdue · 1 reminder due today/)).toBeTruthy();
    expect(store.queries.at(-1)).toBe('?due_on_or_before=2027-01-08&limit=500&offset=450');
  }, 30_000);

  it('takes the later of two copies when a reminder moves between pages', async () => {
    const backlog = Array.from({ length: 500 }, (_, i) => reminder(100 + i, `Overdue ${i}`, '2026-12-01'));
    const store = reminderStore(...backlog, deck);
    setup(undefined, (url, request) => {
      // Between the two pages, another client snoozes a reminder from the first to the end of the list.
      if (url.searchParams.has('offset')) {
        Object.assign(store.rows.get(100)!, { snoozed_until: '2027-01-05', effective_date: '2027-01-05' });
      }
      return store.respond(url, request);
    });
    await screen.findByText('Send the deck');
    const rows = [...document.querySelectorAll<HTMLElement>('li[data-reminder]')];
    expect(rows.at(-1)!.textContent).toContain('Tuesday, Jan 5');
    // The rows stay in date order.
    expect(rows.map((row) => Number(row.dataset.reminder))).toEqual([...backlog.slice(1).map((row) => row.id), 1, 100]);
  }, 30_000);

  it('keeps only the latest Undo, across reminders and after leaving Pulse', async () => {
    const call = reminder(1, 'Call', '2027-01-01');
    const other = reminder(2, 'Call', '2027-01-01', { person_name: 'Bo Example' });
    const store = reminderStore(call, other);
    const { unmount, client } = remind(store);
    const snooze = async (choice: string) => {
      await fireEvent.click((await screen.findAllByRole('button', { name: /^Snooze: Call/ }))[0]!);
      await fireEvent.click(await screen.findByRole('menuitem', { name: choice }));
    };
    await fireEvent.click((await screen.findAllByRole('button', { name: /^Done: Call/ }))[1]!);
    await screen.findByText('Marked “Call” done');
    await snooze('Tomorrow');
    await screen.findByText('Snoozed “Call” until Saturday, Jan 2');
    // Another reminder's Undo goes too.
    expect(screen.queryByText('Marked “Call” done')).toBeNull();
    unmount();
    render(PulseWorkspace, { client, onOpenPerson: vi.fn(), onOpenTimeline: vi.fn(), onOpenSources: vi.fn(), onOpenPeople: vi.fn() });
    await snooze('In 3 days');
    await screen.findByText('Snoozed “Call” until Monday, Jan 4');
    expect(screen.queryByText('Snoozed “Call” until Saturday, Jan 2')).toBeNull();
    await fireEvent.click(button('Undo'));
    await vi.waitFor(() => expect(store.writes.at(-1)).toEqual(['patch 1', { snoozed_until: '2027-01-02' }]));
  });

  const snoozeDeck = async (choice: string) => {
    await fireEvent.click(await screen.findByRole('button', { name: /^Snooze: Send the deck/ }));
    await fireEvent.click(await screen.findByRole('menuitem', { name: choice }));
  };

  it('shows no older Undo while a second snooze is on its way', async () => {
    const store = reminderStore(deck);
    remind(store);
    await snoozeDeck('Tomorrow');
    await screen.findByText('Snoozed “Send the deck” until Saturday, Jan 2');
    const release = store.hold();
    const reads = store.queries.length;
    await snoozeDeck('In 3 days');
    await vi.waitFor(() => expect(store.queries).toHaveLength(reads + 1));
    expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull();
    release();
    await screen.findByText('Snoozed “Send the deck” until Monday, Jan 4');
    await fireEvent.click(button('Undo'));
    await vi.waitFor(() => expect(store.writes.at(-1)).toEqual(['patch 1', { snoozed_until: '2027-01-02' }]));
  });

  it('writes a snooze chosen just before leaving Pulse', async () => {
    const store = reminderStore(deck);
    const { unmount } = remind(store);
    await screen.findByText('Send the deck');
    const release = store.hold();
    await snoozeDeck('Tomorrow');
    await vi.waitFor(() => expect(store.queries).toHaveLength(2));
    unmount();
    release();
    await vi.waitFor(() => expect(store.writes).toEqual([['snooze 1', { until: '2027-01-02' }]]));
  });

  it('keeps the newer Undo when a write from before leaving Pulse answers late', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const store = reminderStore(deck);
    let release!: () => void;
    const late = new Promise<void>((resolve) => { release = resolve; });
    render(FlashBanner);
    const { unmount, client } = setup(undefined, async (url, request) => {
      const answer = await store.respond(url, request);
      // The first snooze is stored at once and answered late.
      if (request.method !== 'GET' && store.writes.length === 1) await late;
      return answer;
    });
    await snoozeDeck('Tomorrow');
    await vi.waitFor(() => expect(store.writes).toHaveLength(1));
    unmount();
    render(PulseWorkspace, { client, onOpenPerson: vi.fn(), onOpenTimeline: vi.fn(), onOpenSources: vi.fn(), onOpenPeople: vi.fn() });
    const second = snoozeDeck('In 3 days');
    // A page that did not wait for the first write would have finished the second snooze by now.
    await vi.advanceTimersByTimeAsync(500);
    release();
    await second;
    await vi.advanceTimersByTimeAsync(500);
    await fireEvent.click(button('Undo'));
    await vi.waitFor(() => expect(store.writes.at(-1)).toEqual(['patch 1', { snoozed_until: '2027-01-02' }]));
  });

  it.each([
    ['Done', 'Could not mark “Book the room” done'],
    ['Snooze', 'Could not snooze “Book the room”'],
  ])('dismisses the Undo of a write that was still pending when a %s starts', async (action, failure) => {
    const store = reminderStore(deck, soon);
    const held: (() => void)[] = [];
    render(FlashBanner);
    setup(undefined, async (url, request) => {
      if (request.method !== 'GET') await new Promise<void>((release) => { held.push(release); });
      return store.respond(url, request);
    });
    await fireEvent.click(await screen.findByRole('button', { name: 'Done: Send the deck, Ada Example' }));
    await fireEvent.click(button(`${action}: Book the room, Ada Example`));
    if (action === 'Snooze') await fireEvent.click(await screen.findByRole('menuitem', { name: 'Tomorrow' }));
    await vi.waitFor(() => expect(held).toHaveLength(1));
    held[0]!();
    await vi.waitFor(() => expect(held).toHaveLength(2));
    expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull();
    store.fail.add(action === 'Done' ? 'complete' : 'snooze');
    held[1]!();
    await screen.findByText(failure);
    expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull();
  });

  it('snoozes from the day and the stored snooze date at the time of the press', async () => {
    const store = reminderStore(deck);
    let today = pulse.today;
    render(FlashBanner);
    setup(() => Response.json({ ...pulse, today }), store.respond);
    await screen.findByText('Send the deck');
    // Midnight passes, and another client snoozes the reminder.
    today = '2027-01-02';
    Object.assign(store.rows.get(1)!, { snoozed_until: '2027-01-06', effective_date: '2027-01-06' });
    await snoozeDeck('Next week');
    await screen.findByText('Snoozed “Send the deck” until Saturday, Jan 9');
    expect(screen.getByRole('heading', { name: 'Saturday, January 2, 2027' })).toBeTruthy();
    expect(screen.getByRole('heading', { name: 'This week' })).toBeTruthy();
    expect(screen.getByText('Ada Example · Saturday, Jan 9')).toBeTruthy();
    await fireEvent.click(button('Undo'));
    await vi.waitFor(() => expect(store.writes).toEqual([
      ['snooze 1', { until: '2027-01-09' }], ['patch 1', { snoozed_until: '2027-01-06' }],
    ]));
  });

  it('does not snooze a reminder it cannot read afresh or one finished elsewhere', async () => {
    const store = reminderStore(deck);
    let down = false;
    render(FlashBanner);
    setup(() => down ? failed() : Response.json(pulse), store.respond);
    await screen.findByText('Send the deck');
    down = true;
    await snoozeDeck('Tomorrow');
    await screen.findByText('Could not snooze “Send the deck”');
    expect(store.writes).toEqual([]);
    down = false;
    // The first message goes, so the next one waited for belongs to the second press.
    dismissFlash();
    store.rows.get(1)!.completed_at = '2027-01-01T09:00:00Z';
    await snoozeDeck('Tomorrow');
    await screen.findByText('Could not snooze “Send the deck”');
    expect(store.writes).toEqual([]);
    expect(screen.queryByText('Send the deck')).toBeNull();
  });

  it('writes Done only after a refresh that is already reading', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const store = reminderStore(deck);
    remind(store);
    await screen.findByText('Send the deck');
    const release = store.hold();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(store.queries).toHaveLength(2);
    await fireEvent.click(button(/^Done: Send the deck/));
    await vi.advanceTimersByTimeAsync(0);
    expect(store.writes).toEqual([]);
    expect(screen.getByText('Send the deck')).toBeTruthy();
    release();
    await screen.findByText('Marked “Send the deck” done');
    await vi.advanceTimersByTimeAsync(0);
    expect(screen.queryByText('Send the deck')).toBeNull();
    expect(store.writes).toEqual([['complete 1', undefined]]);
  });

  it('shows a reminder instead of the welcome page, which returns once it is done', async () => {
    const store = reminderStore(deck);
    remind(store, { ...quiet, cadence_coverage: { total: 0, scheduled: 0, no_list: 0, overdue: 0, unknown: 0 } });
    await screen.findByText('Send the deck');
    expect(screen.queryByText('Welcome to Pulse')).toBeNull();
    expect(screen.queryByText('Nothing due today')).toBeNull();
    button('Done: Send the deck, Ada Example').focus();
    await fireEvent.click(button('Done: Send the deck, Ada Example'));
    await screen.findByText('Welcome to Pulse');
    await vi.waitFor(() => expect(document.activeElement).toBe(button('Add a source')));
  });

  it('presses Done and Snooze with d and s on a reminder row only', async () => {
    const store = reminderStore(late, deck, soon);
    remind(store);
    await screen.findByText('Send the deck');
    // Elsewhere both keys stay with the global shortcuts.
    for (const key of ['d', 's']) expect(await fireEvent.keyDown(button(/^Open Ada, Birthday/), { key })).toBe(true);
    // A held key is claimed without acting.
    expect(await fireEvent.keyDown(rowHit('Send the deck'), { key: 'd', repeat: true })).toBe(false);

    rowHit('Send the deck').focus();
    expect(await fireEvent.keyDown(document.activeElement!, { key: 's' })).toBe(false);
    const tomorrow = await screen.findByRole('menuitem', { name: 'Tomorrow' });
    await vi.waitFor(() => expect(document.activeElement).toBe(tomorrow));
    // In the open menu the keys belong to it: arrows stay off the rows and d finishes nothing.
    await fireEvent.keyDown(tomorrow, { key: 'ArrowDown' });
    expect(document.activeElement).toBe(screen.getByRole('menuitem', { name: 'In 3 days' }));
    await fireEvent.keyDown(document.activeElement!, { key: 'd' });
    await fireEvent.keyDown(document.activeElement!, { key: 'Escape' });
    expect(store.writes).toEqual([]);

    // Focus goes to the row now in the finished row's place, so the next d finishes that one.
    rowHit('Send the deck').focus();
    expect(await fireEvent.keyDown(document.activeElement!, { key: 'd' })).toBe(false);
    await vi.waitFor(() => expect(document.activeElement).toBe(rowHit('Book the room')));
    await fireEvent.keyDown(document.activeElement!, { key: 'd' });
    await vi.waitFor(() => expect(document.activeElement).toBe(button(/^Open Ada, Birthday/)));
    expect(store.writes.map(([call]) => call)).toEqual(['complete 1', 'complete 3']);
  });

  it('uses the daemon day and lists dates through day seven before overdue people', async () => {
    vi.useFakeTimers({ toFake: ['Date'], now: new Date('2030-06-01T12:00:00Z') });
    const { onOpenPerson } = setup();
    await screen.findByRole('heading', { name: 'Friday, January 1, 2027' });
    expect(screen.getByText('1 person to catch up with · 1 birthday this week')).toBeTruthy();
    expect(screen.getAllByRole('heading').slice(1).map((h) => h.textContent)).toEqual([
      'Up next', 'Birthdays and dates', 'Catch up',
    ]);
    expect(screen.getByText('Birthday · Friday, Jan 8')).toBeTruthy();
    expect(screen.queryByText('Bo')).toBeNull();
    expect(screen.getByText('Unnamed person')).toBeTruthy();
    expect(screen.getByText('3 weeks past due')).toBeTruthy();
    await fireEvent.click(button(/Ada/));
    expect(onOpenPerson).toHaveBeenCalledWith(1);
    await fireEvent.click(button(/Unnamed person/));
    expect(onOpenPerson).toHaveBeenLastCalledWith(3);
  });

  it('moves focus across groups and leaves Enter to the button', async () => {
    setup();
    await screen.findByText('Ada');
    const rows = document.querySelector<HTMLElement>('[data-pulse-rows]')!;
    rows.focus();
    const first = button(/Ada/);
    const last = button(/Unnamed person/);
    for (const [key, target] of [
      ['j', first], ['j', last], ['k', first], ['ArrowDown', last], ['ArrowUp', first],
      ['End', last], ['Home', first],
    ] as const) {
      await fireEvent.keyDown(document.activeElement!, { key });
      expect(document.activeElement).toBe(target);
    }
    expect(await fireEvent.keyDown(first, { key: 'Enter' })).toBe(true);
  });

  it.each([
    ['everyone is caught up', { ...coverage, overdue: 0 }, null],
    ['a due date is unknown', { total: 4, no_list: 1, scheduled: 0, overdue: 0, unknown: 3 }, '3 people on a contact list have no due date yet.'],
  ])('leaves both groups out and keeps Timeline available when %s', async (_, cadence_coverage, noDueDate) => {
    const { onOpenTimeline } = setup(() => Response.json({ ...pulse, dates: [], people: [], cadence_coverage }));
    await screen.findByRole('button', { name: 'Open Timeline' });
    expect(screen.queryByText(/no due date yet/)?.textContent ?? null).toBe(noDueDate);
    expect(screen.queryAllByText('All caught up')).toHaveLength(noDueDate ? 0 : 1);
    // The empty line in the body, and the day line too when a due date is unknown.
    expect(screen.getAllByText('Nothing due today')).toHaveLength(noDueDate ? 2 : 1);
    expect(screen.queryByRole('heading', { name: 'Catch up' })).toBeNull();
    expect(screen.queryByRole('list')).toBeNull();
    await fireEvent.click(button('Open Timeline'));
    expect(onOpenTimeline).toHaveBeenCalledOnce();
  });

  it('welcomes an empty archive and opens Sources, People and the contact list guide', async () => {
    const { onOpenSources, onOpenPeople, onOpenTimeline } = setup(() => Response.json({
      ...pulse, dates: [], people: [], cadence_coverage: { total: 0, scheduled: 0, no_list: 0, overdue: 0, unknown: 0 },
    }));
    await screen.findByText('Welcome to Pulse');
    expect(screen.getByText(/upcoming birthdays and who you should catch up with/)).toBeTruthy();
    expect(screen.queryByText('Nothing due today')).toBeNull();
    expect(screen.queryByText('Up next')).toBeNull();
    await fireEvent.click(button('Open Timeline'));
    expect(onOpenTimeline).toHaveBeenCalledOnce();
    await fireEvent.click(button('Add a source'));
    expect(onOpenSources).toHaveBeenCalledOnce();
    await fireEvent.click(button('Save the people you talk to'));
    expect(onOpenPeople).toHaveBeenCalledOnce();
    expect(screen.getByRole('link', { name: 'Put people on a contact list' }).getAttribute('href')).toContain('/usage/people/');
  });

  it('retries the first load', async () => {
    let ready = false;
    setup(() => ready ? Response.json(pulse) : failed());
    await screen.findByText('Could not load Pulse');
    ready = true;
    await fireEvent.click(button('Try again'));
    await screen.findByText('Ada');
  });

  it('keeps loaded rows on a same-count refresh and resets on a new day', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let finishPage!: (response: Response) => void;
    const page = new Promise<Response>((resolve) => { finishPage = resolve; });
    let today = firstPage.today;
    let dates: PulseResponse['dates'] = [];
    const { requests } = setup((url) => url.searchParams.has('people_cursor') ? page : Response.json({ ...firstPage, today, dates }));
    await screen.findByText('2 people to catch up with');
    expect(screen.queryByText('Birthdays and dates')).toBeNull();
    button('Load more').focus();
    await fireEvent.click(button('Load more'));
    // Natively disabling it would drop keyboard focus, and a second press requests nothing.
    expect(button('Loading…').getAttribute('aria-disabled')).toBe('true');
    await fireEvent.click(button('Loading…'));
    expect(requests).toHaveLength(2);
    const url = new URL(requests[1]!.url);
    expect(url.pathname).toBe('/api/v1/pulse');
    expect(Object.fromEntries(url.searchParams)).toEqual({ people_cursor: 'next+page' });
    // A person whose due date moved between the two requests is sent again.
    finishPage(Response.json({
      ...pulse, people: [person(3), person(4, 'Cal')], cadence_coverage: { ...coverage, total: 4, scheduled: 3, overdue: 3 },
    }));
    await screen.findByText('Cal');
    // The count stays with the first page until the next refresh.
    expect(screen.getByText('2 people to catch up with')).toBeTruthy();
    expect(screen.getAllByRole('listitem').map((row) => row.textContent)).toMatchObject([
      expect.stringContaining('Unnamed person'), expect.stringContaining('Cal'),
    ]);
    expect(screen.queryByText('Load more')).toBeNull();
    // The button is gone, so focus waits on the row before the new ones.
    expect(document.activeElement).toBe(button(/Unnamed person/));
    // A same-day refresh brings new dates and leaves Catch up as it is.
    dates = [birthday];
    await vi.advanceTimersByTimeAsync(60_000);
    expect(requests).toHaveLength(3);
    await screen.findByText('Birthday · Friday, Jan 8');
    expect(screen.getByText('Cal')).toBeTruthy();
    expect(screen.queryByText('Load more')).toBeNull();
    today = '2027-01-02';
    await vi.advanceTimersByTimeAsync(60_000);
    await screen.findByRole('heading', { name: 'Saturday, January 2, 2027' });
    expect(screen.queryByText('Cal')).toBeNull();
    expect(button('Load more')).toBeTruthy();
  });

  it('refreshes the first page after Load more fails even when the count stays the same', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let people = firstPage.people;
    setup((url) => url.searchParams.has('people_cursor') ? failed() : Response.json({ ...firstPage, people }));
    await screen.findByText('Unnamed person');
    await fireEvent.click(button('Load more'));
    await screen.findByText('Could not load more people');
    people = [person(4, 'Cal')];
    await vi.advanceTimersByTimeAsync(60_000);
    expect(screen.queryByText('Unnamed person')).toBeNull();
    expect(screen.getByText('Cal')).toBeTruthy();
  });

  it('replaces loaded pages when the overdue count changes between refreshes', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let refreshed = false;
    setup((url) => {
      if (url.searchParams.has('people_cursor')) return Response.json({ ...pulse, people: [person(4, 'Cal')] });
      return Response.json(refreshed ? { ...pulse, dates: [], people: [person(4, 'Cal')] } : firstPage);
    });
    await screen.findByText('Unnamed person');
    await fireEvent.click(button('Load more'));
    await screen.findByText('Cal');
    refreshed = true;
    await vi.advanceTimersByTimeAsync(60_000);
    expect(screen.getByText('1 person to catch up with')).toBeTruthy();
    expect(screen.queryByText('Unnamed person')).toBeNull();
    expect(screen.getByText('Cal')).toBeTruthy();
  });

  it.each([
    ['with an overdue person', 1, undefined],
    ['with nobody overdue', 0, undefined],
    ['after Load more', 1, true],
    ['after the job ends between two pages', 1, false],
  ])('says due dates are being updated %s, until a refresh has new ones', async (_, overdue, pageStale) => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let stale = true;
    setup((url) => {
      if (url.searchParams.has('people_cursor')) return Response.json({ ...pulse, dates: [], stale: pageStale, people: [person(4, 'Cal')] });
      return Response.json({
        ...pulse, dates: [], stale, people: overdue ? [person(3)] : [], cadence_coverage: { ...coverage, overdue },
        people_next_cursor: pageStale === undefined ? undefined : 'next',
      });
    });
    const line = await screen.findByText(UPDATING);
    expect(screen.getByRole('status').textContent?.trim()).toBe(UPDATING);
    expect(screen.getByRole('heading', { name: 'Catch up' })).toBeTruthy();
    expect(screen.queryAllByRole('listitem')).toHaveLength(overdue);
    expect(screen.queryByText(/All caught up|Nothing due today/)).toBeNull();
    if (pageStale !== undefined) {
      await fireEvent.click(button('Load more'));
      await screen.findByText('Cal');
    }
    // A refresh that is still stale keeps the line as it was, so it isn't announced again, and keeps loaded pages.
    await vi.advanceTimersByTimeAsync(60_000);
    expect(screen.getByText(UPDATING)).toBe(line);
    expect(screen.queryByText('Cal') !== null).toBe(pageStale !== undefined);
    stale = false;
    await vi.advanceTimersByTimeAsync(60_000);
    await vi.waitFor(() => expect(screen.queryByText(UPDATING)).toBeNull());
    expect(screen.queryByText('Cal')).toBeNull();
    expect(screen.queryAllByText('All caught up')).toHaveLength(overdue ? 0 : 1);
    expect(screen.queryAllByText('Nothing due today')).toHaveLength(overdue ? 0 : 1);
    expect(screen.queryByRole('heading', { name: 'Catch up' }) !== null).toBe(overdue > 0);
  });

  const dropped = () => { throw new TypeError('network down'); };
  const refused = () => Response.json({ error: 'invalid_cursor' }, { status: 400 });

  it.each([
    ['a dropped request', 'Try again', true, dropped],
    ['a dropped request', 'the next refresh', true, dropped],
    ['a 503', 'Try again', true, failed],
    ['a 503', 'the next refresh', true, failed],
    ['a refused cursor', 'Try again', false, refused],
    ['a refused cursor', 'the next refresh', false, refused],
  ])('after %s on a later page, %s keeps the loaded rows: %s', async (_, recovery, kept, fail) => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let thirds = 0;
    const { requests } = setup((url) => {
      if (!url.searchParams.has('people_cursor')) return Response.json(firstPage);
      if (url.searchParams.get('people_cursor') === 'next+page') return Response.json({ ...pulse, people: [person(4, 'Cal')], people_next_cursor: 'third' });
      return thirds++ ? Response.json({ ...pulse, people: [person(5, 'Dee')] }) : fail();
    });
    (await screen.findByRole('button', { name: 'Load more' })).focus();
    await fireEvent.click(button('Load more'));
    await screen.findByText('Cal');
    // The button stays, and focus still waits on the row before the new ones.
    expect(document.activeElement).toBe(button(/Unnamed person/));
    button('Load more').focus();
    await fireEvent.click(button('Load more'));
    await screen.findByText('Could not load more people');
    expect(document.activeElement).toBe(button(/Cal/));
    if (recovery === 'Try again') await fireEvent.click(button(recovery));
    else await vi.advanceTimersByTimeAsync(60_000);
    await vi.waitFor(() => expect(screen.queryByText('Could not load more people')).toBeNull());
    expect(screen.queryByText('Cal') !== null).toBe(kept);
    // Try again has already asked for the failed page; otherwise Load more is back.
    if (!kept || recovery !== 'Try again') await fireEvent.click(button('Load more'));
    await screen.findByText(kept ? 'Dee' : 'Cal');
    expect(new URL(requests.at(-1)!.url).searchParams.get('people_cursor')).toBe(kept ? 'third' : 'next+page');
  });

  it('holds Load more, focus and all, while a refresh runs and after it fails', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const refreshes: ((response: Response) => void)[] = [];
    let loads = 0;
    const { requests } = setup((url) => {
      if (url.searchParams.has('people_cursor')) return Response.json({ ...pulse, people: [person(4, 'Cal')] });
      return ++loads === 1 ? Response.json(firstPage) : new Promise((resolve) => { refreshes.push(resolve); });
    });
    const more = await screen.findByRole('button', { name: 'Load more' });
    more.focus();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(more.getAttribute('aria-disabled')).toBe('true');
    expect(document.activeElement).toBe(more);
    await fireEvent.click(more);
    expect(requests).toHaveLength(2);
    refreshes[0]!(failed());
    await screen.findByText('Could not load Pulse');
    // The next refresh leaves the notice up until it has an answer.
    await vi.advanceTimersByTimeAsync(60_000);
    expect(screen.getByText('Could not load Pulse')).toBeTruthy();
    refreshes[1]!(failed());
    await vi.waitFor(() => expect(more.getAttribute('aria-disabled')).not.toBe('true'));
    expect(button('Load more')).toBe(more);
    expect(document.activeElement).toBe(more);
    await fireEvent.click(more);
    await screen.findByText('Cal');
    expect(screen.queryByText('Could not load Pulse')).toBeNull();
  });

  it.each([
    ['a person', /Open Bo, 3 weeks/, 3],
    ['a date', /Open Bo, Birthday/, 2],
  ])('keeps focus on %s when a row before it leaves on refresh', async (_, name, id) => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let left = false;
    const dates = [birthday, { ...birthday, person_id: 2, display_name: 'Bo' }];
    const people = [person(6, 'Al'), person(3, 'Bo')];
    const { onOpenPerson } = setup(() => Response.json({
      ...pulse, dates: left ? dates.slice(1) : dates, people: left ? people.slice(1) : people,
      cadence_coverage: { ...coverage, overdue: left ? 1 : 2 },
    }));
    await screen.findByText('Ada');
    button(name).focus();
    left = true;
    await vi.advanceTimersByTimeAsync(60_000);
    await vi.waitFor(() => expect(screen.queryByText('Ada')).toBeNull());
    await fireEvent.click(document.activeElement!);
    expect(onOpenPerson).toHaveBeenCalledWith(id);
  });

  it('refreshes while visible and retains the previous day on failure until retry', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const hidden = vi.spyOn(document, 'hidden', 'get').mockReturnValue(true);
    onTestFinished(() => hidden.mockRestore());
    let loads = 0;
    setup((url) => {
      if (url.searchParams.has('people_cursor')) return Response.json({ ...pulse, people: [person(4, 'Cal')] });
      return ++loads === 2 ? failed() : Response.json(firstPage);
    });
    await fireEvent.click(await screen.findByRole('button', { name: 'Load more' }));
    await screen.findByText('Cal');
    await vi.advanceTimersByTimeAsync(60_000);
    expect(loads).toBe(1);
    hidden.mockReturnValue(false);
    await vi.advanceTimersByTimeAsync(60_000);
    await screen.findByText('Could not load Pulse');
    expect(screen.getByText('Cal')).toBeTruthy();
    // The day is the same, so only asking again drops the loaded page.
    await fireEvent.click(button('Try again'));
    await vi.waitFor(() => expect(screen.queryByText('Cal')).toBeNull());
    expect(screen.queryByText('Could not load Pulse')).toBeNull();
    expect(button('Load more')).toBeTruthy();
  });

  it('aborts a pending load when leaving Pulse', async () => {
    const { requests, unmount } = setup(() => new Promise(() => {}));
    expect(screen.getByText('Loading Pulse…')).toBeTruthy();
    await vi.waitFor(() => expect(requests).toHaveLength(1));
    unmount();
    expect(requests[0]!.signal.aborted).toBe(true);
  });
});
