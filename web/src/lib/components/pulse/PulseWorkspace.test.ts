import { fireEvent, render, screen, within } from '@testing-library/svelte';
import { afterEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import { createAPIClient } from '../../api/client';
import type { PulseResponse, TimelineEntry, TimelineResult } from '../../api/generated/models';
import { overduePerson } from '../../directory/entity-data.test-support';
import { entries } from '../../timeline/fixtures.test-support';
import PulseWorkspace from './PulseWorkspace.svelte';

const person = (id: number, display_name?: string) => overduePerson(id, display_name, 22);

const birthday = { person_id: 1, display_name: 'Ada', date_kind: 'birthday', on: '2027-01-08', days_until: 7 };
const coverage = { total: 3, no_list: 1, scheduled: 2, overdue: 1, unknown: 0 };
const pulse: PulseResponse = {
  activity: [], streak: 0,
  today: '2027-01-01', timezone: 'UTC', stale: false, cadence_coverage: coverage,
  dates: [birthday, { ...birthday, person_id: 2, display_name: 'Bo', on: '2027-01-09', days_until: 8 }],
  people: [person(3)],
};
const firstPage = {
  ...pulse, dates: [], people_next_cursor: 'next+page',
  cadence_coverage: { ...coverage, overdue: 2 },
};

const timeline: TimelineResult = {
  mode: 'day', now: '2027-01-01T08:00:00Z', timezone: 'UTC', timezone_is_default: false,
  window: { from: '2027-01-01', to: '2027-01-01' },
};
// A calendar event with no transcript: its title opens the event's own message.
const meeting: TimelineEntry = {
  ...entries[0]!, ref: 'evt:21@20270102T100000Z', anchor_ref: 'evt:21@20270102T100000Z', time: '2027-01-02T10:00:00Z',
  meeting: { ...entries[0]!.meeting!, start: '2027-01-02T10:00:00Z', end: '2027-01-02T11:00:00Z', linked_transcript_ids: [] },
  open: [{ tool: 'get_meeting_record', args: { ref: 'evt:21@20270102T100000Z' } }],
};

function setup(
  respond: (url: URL) => Response | Promise<Response> = () => Response.json(pulse),
  meetings: () => Response | Promise<Response> = () => Response.json(timeline),
) {
  /** Pulse's own requests; Timeline's are kept apart. */
  const requests: Request[] = [];
  const meetingRequests: Request[] = [];
  const client = createAPIClient(async (input) => {
    const request = input as Request;
    const url = new URL(request.url);
    if (url.pathname === '/api/v1/timeline') {
      meetingRequests.push(request);
      return meetings();
    }
    requests.push(request);
    return respond(url);
  });
  const navigation = {
    onOpenPerson: vi.fn(), onOpenTimeline: vi.fn(), onOpenSources: vi.fn(), onOpenPeople: vi.fn(),
    onOpenMessage: vi.fn(), onOpenMeeting: vi.fn(),
  };
  const view = render(PulseWorkspace, { client, ...navigation });
  return { ...view, ...navigation, requests, meetingRequests };
}

// The cards have their own lists, rows and status, so Up next is asked on its own.
const upNext = () => within(document.querySelector<HTMLElement>('.next')!);
const card = (name: string) => within(screen.getByRole('region', { name }));

const button = (name: string | RegExp) => screen.getByRole('button', { name });
const failed = () => Response.json({ error: 'unavailable' }, { status: 503 });

const UPDATING = 'Due dates are being updated, so someone you just contacted may still show.';

describe('Pulse workspace', () => {
  afterEach(() => { vi.useRealTimers(); });

  it('uses the daemon day and lists dates through day seven before overdue people', async () => {
    vi.useFakeTimers({ toFake: ['Date'], now: new Date('2030-06-01T12:00:00Z') });
    const { onOpenPerson } = setup();
    await screen.findByRole('heading', { name: 'Friday, January 1, 2027' });
    expect(screen.getByText('1 overdue · 1 birthday this week')).toBeTruthy();
    expect(screen.getAllByRole('heading').slice(1).map((h) => h.textContent)).toEqual([
      'Up next', 'Birthdays and dates', 'Catch up',
      'Activity', 'Keeping up', 'Coming up', 'Meetings in the next 48 hours', 'Birthdays and dates',
    ]);
    expect(screen.getByText('Birthday · Friday, Jan 8')).toBeTruthy();
    expect(upNext().queryByText('Bo')).toBeNull();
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
    expect(upNext().queryByRole('list')).toBeNull();
    await fireEvent.click(button('Open Timeline'));
    expect(onOpenTimeline).toHaveBeenCalledOnce();
  });

  it('welcomes an empty archive and opens Sources, People and the contact list guide', async () => {
    let answer!: (response: Response) => void;
    const { onOpenSources, onOpenPeople, onOpenTimeline } = setup(() => Response.json({
      ...pulse, dates: [], people: [], cadence_coverage: { total: 0, scheduled: 0, no_list: 0, overdue: 0, unknown: 0 },
    }), () => new Promise((resolve) => { answer = resolve; }));
    await screen.findByText('Welcome to Pulse');
    expect(screen.getByText(/upcoming birthdays and who you should catch up with/)).toBeTruthy();
    expect(screen.queryByText('Nothing due today')).toBeNull();
    expect(screen.queryByText('Up next')).toBeNull();
    expect(screen.queryByRole('region', { name: 'Activity' })).toBeNull();
    await fireEvent.click(button('Open Timeline'));
    expect(onOpenTimeline).toHaveBeenCalledOnce();
    await fireEvent.click(button('Add a source'));
    expect(onOpenSources).toHaveBeenCalledOnce();
    await fireEvent.click(button('Save the people you talk to'));
    expect(onOpenPeople).toHaveBeenCalledWith();
    expect(screen.getByRole('link', { name: 'Put people on a contact list' }).getAttribute('href')).toContain('/usage/people/');
    // A meeting Timeline knows of is something to show, so the cards take the welcome's place.
    answer(Response.json({ ...timeline, upcoming: [meeting] }));
    await screen.findByRole('link', { name: 'Planning meeting' });
    expect(screen.queryByText('Welcome to Pulse')).toBeNull();
  });

  // Nothing for Welcome to hide unless a test adds it.
  const empty: PulseResponse = {
    ...pulse, dates: [], people: [], cadence_coverage: { total: 0, scheduled: 0, no_list: 0, overdue: 0, unknown: 0 },
  };

  it('shows activity when no saved person counts toward cadence', async () => {
    setup(() => Response.json({ ...empty, activity: [{ date: '2026-12-30', email: 1, chat: 0, meeting: 0, other: 0 }] }));
    const activity = within(await screen.findByRole('region', { name: 'Activity' }));
    expect(activity.getByRole('button', { name: 'Wed, Dec 30: 1 email' })).toBeTruthy();
    expect(screen.queryByText('Welcome to Pulse')).toBeNull();
  });

  it('says the calendar is too large for Activity instead of drawing it or welcoming', async () => {
    const { activity: _, ...tooLarge } = empty;
    setup(() => Response.json(tooLarge));
    const activity = within(await screen.findByRole('region', { name: 'Activity' }));
    expect(activity.getByText("Can't show activity: your calendar has too many repeating meetings.")).toBeTruthy();
    expect(activity.queryByRole('button')).toBeNull();
    expect(activity.queryByText(/in the last four weeks/)).toBeNull();
    expect(screen.queryByText('Welcome to Pulse')).toBeNull();
    expect(screen.queryByText(/days in a row/)).toBeNull();
  });

  it('shows a failed or incomplete meeting read instead of Welcome', async () => {
    let answer!: (response: Response) => void;
    let first = true;
    setup(() => Response.json(empty), () => {
      if (!first) return new Promise((resolve) => { answer = resolve; });
      first = false;
      return failed();
    });
    await screen.findByText('Could not load meetings');
    expect(screen.queryByText('Welcome to Pulse')).toBeNull();
    await fireEvent.click(button('Try again'));
    // The retry says it is running, and Welcome doesn't come back meanwhile.
    expect(screen.getByText('Loading meetings…')).toBeTruthy();
    expect(screen.queryByText('Could not load meetings')).toBeNull();
    expect(screen.queryByText('Welcome to Pulse')).toBeNull();
    answer(Response.json({ ...timeline, calendar_warnings: [{ ref: 'evt:90', reason: 'unsupported' }] }));
    await screen.findByText("Some recurring meetings couldn't be read, so meetings may be missing.");
    expect(screen.queryByText('Welcome to Pulse')).toBeNull();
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
    await screen.findByText('2 overdue');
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
    expect(screen.getByText('2 overdue')).toBeTruthy();
    expect(upNext().getAllByRole('listitem').map((row) => row.textContent)).toMatchObject([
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
    expect(screen.getByText('1 overdue')).toBeTruthy();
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
    expect(upNext().getByRole('status').textContent?.trim()).toBe(UPDATING);
    expect(screen.getByRole('heading', { name: 'Catch up' })).toBeTruthy();
    expect(upNext().queryAllByRole('listitem')).toHaveLength(overdue);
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

  it('aborts a pending load when leaving Pulse', () => {
    const pending = () => new Promise<Response>(() => {});
    const { requests, meetingRequests, unmount } = setup(pending, pending);
    expect(screen.getByText('Loading Pulse…')).toBeTruthy();
    unmount();
    expect(requests[0]!.signal.aborted).toBe(true);
    expect(meetingRequests[0]!.signal.aborted).toBe(true);
  });

  it('draws twelve weeks of activity, compares four of them and adds the streak to the day line', async () => {
    setup(() => Response.json({
      ...pulse, streak: 12,
      activity: [
        { date: '2026-12-30', email: 2, chat: 0, meeting: 1, other: 0 },
        { date: '2026-11-25', email: 0, chat: 1, meeting: 0, other: 0 },
      ],
    }));
    await screen.findByText('1 overdue · 1 birthday this week · 12 days in a row');
    const activity = card('Activity');
    expect(activity.getByRole('button', { name: 'Wed, Dec 30: 2 emails, 1 meeting' })).toBeTruthy();
    expect(activity.getByRole('button', { name: 'Thu, Dec 31: No activity' })).toBeTruthy();
    expect(activity.getByText('3 messages and meetings in the last four weeks · 2 more than the four before')).toBeTruthy();
  });

  it('counts who is within cadence, opens each group in People and jumps to Catch up', async () => {
    const { onOpenPeople } = setup(() => Response.json({
      ...pulse, people: [person(3), person(4, 'Cal')],
      cadence_coverage: { total: 48, no_list: 6, scheduled: 39, overdue: 11, unknown: 3 },
    }));
    await screen.findByText('28 of 42 within cadence');
    const keeping = card('Keeping up');
    for (const [name, cadence] of [[/28 Within cadence/, 'ok'], [/11 Overdue/, 'overdue'], [/3 No contact yet/, 'unknown']] as const) {
      await fireEvent.click(keeping.getByRole('button', { name }));
      expect(onOpenPeople).toHaveBeenLastCalledWith(cadence);
    }
    await fireEvent.click(keeping.getByRole('button', { name: '11 to catch up' }));
    expect(document.activeElement).toBe(button(/Unnamed person/));
  });

  it('offers Choose people with nobody on a list, and no jump with nobody overdue', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let cadence_coverage = { total: 2, no_list: 2, scheduled: 0, overdue: 0, unknown: 0 };
    const { onOpenPeople } = setup(() => Response.json({ ...pulse, people: [], cadence_coverage }));
    await screen.findByText('No one is on a contact list yet');
    expect(card('Keeping up').queryByRole('img')).toBeNull();
    await fireEvent.click(button('Choose people'));
    expect(onOpenPeople).toHaveBeenLastCalledWith();
    cadence_coverage = { total: 3, no_list: 1, scheduled: 2, overdue: 0, unknown: 0 };
    await vi.advanceTimersByTimeAsync(60_000);
    await screen.findByText('2 of 2 within cadence');
    expect(screen.queryByText(/to catch up/)).toBeNull();
  });

  it('shows meetings of the next 48 hours, then the dates of days 8 to 14, and opens each', async () => {
    const later = { ...birthday, person_id: 5, display_name: 'Di', on: '2027-01-15', days_until: 14 };
    const { onOpenPerson, onOpenMessage, onOpenMeeting, meetingRequests } = setup(
      () => Response.json({ ...pulse, dates: [...pulse.dates, later] }),
      () => Response.json({ ...timeline, timezone: 'America/Chicago', upcoming: [meeting, entries[0]] }),
    );
    const coming = within(await screen.findByRole('region', { name: 'Coming up' }));
    const [calendar, transcript] = await coming.findAllByRole('link', { name: 'Planning meeting' });
    expect(Object.fromEntries(new URL(meetingRequests[0]!.url).searchParams)).toEqual({ mode: 'day', days: '1', format: 'json' });
    expect(coming.getByText(/^Times are in /)).toBeTruthy();
    expect(coming.queryByRole('button', { name: 'Around' })).toBeNull();
    // Day seven stays in Up next; days eight to fourteen are here.
    expect(coming.queryByText('Ada')).toBeNull();
    expect(coming.getByText('Birthday · Saturday, Jan 9')).toBeTruthy();
    await fireEvent.click(coming.getByRole('button', { name: /Open Di, Birthday/ }));
    expect(onOpenPerson).toHaveBeenLastCalledWith(5);
    await fireEvent.click(calendar!);
    expect(onOpenMessage).toHaveBeenLastCalledWith(21);
    await fireEvent.click(transcript!);
    expect(onOpenMeeting).toHaveBeenLastCalledWith(11);
  });

  const warned = { ...timeline, calendar_warnings: [{ ref: 'evt:90', reason: 'unsupported' }] };
  const missing = "Some recurring meetings couldn't be read, so meetings may be missing.";

  it.each([
    ['dates but no meetings', [birthday, pulse.dates[1]!], timeline, ['Meetings in the next 48 hours', 'No meetings']],
    ['neither', [birthday], timeline, ['Nothing coming up']],
    ['an unreadable series and no dates', [], warned, ['Meetings in the next 48 hours', missing]],
  ])('says what is coming up with %s', async (_, dates, result, said) => {
    setup(() => Response.json({ ...pulse, dates }), () => Response.json(result));
    await screen.findByText(said.at(-1)!);
    for (const text of ['Meetings in the next 48 hours', 'No meetings', 'Nothing coming up', missing]) {
      expect(card('Coming up').queryByText(text) !== null).toBe(said.includes(text));
    }
  });

  it('shows dates while meetings load, and retries meetings alone after they fail', async () => {
    let answer!: (response: Response) => void;
    let first = true;
    const { requests, meetingRequests } = setup(undefined, () => {
      if (!first) return Response.json({ ...timeline, upcoming: [meeting] });
      first = false;
      return new Promise((resolve) => { answer = resolve; });
    });
    await screen.findByText('Loading meetings…');
    expect(card('Coming up').getByText('Bo')).toBeTruthy();
    answer(failed());
    await screen.findByText('Could not load meetings');
    const coming = card('Coming up');
    expect(coming.queryByText(/No meetings|Nothing coming up|Loading meetings/)).toBeNull();
    // The rest of Pulse is untouched.
    expect(coming.getByText('Bo')).toBeTruthy();
    expect(upNext().getByText('Ada')).toBeTruthy();
    expect(screen.queryByText('Could not load Pulse')).toBeNull();
    await fireEvent.click(coming.getByRole('button', { name: 'Try again' }));
    await coming.findByRole('link', { name: 'Planning meeting' });
    expect(screen.queryByText('Could not load meetings')).toBeNull();
    expect(requests).toHaveLength(1);
    expect(meetingRequests).toHaveLength(2);
  });

  it('refreshes the cards while loaded pages stay, and reads Timeline only on open', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let refreshed = false;
    const { meetingRequests } = setup((url) => {
      if (url.searchParams.has('people_cursor')) return Response.json({ ...pulse, people: [person(4, 'Cal')] });
      return Response.json(refreshed
        ? { ...firstPage, streak: 3, cadence_coverage: { ...firstPage.cadence_coverage, total: 9, scheduled: 8 } }
        : firstPage);
    });
    await screen.findByText('0 of 2 within cadence');
    await fireEvent.click(button('Load more'));
    await screen.findByText('Cal');
    expect(meetingRequests).toHaveLength(1);
    refreshed = true;
    await vi.advanceTimersByTimeAsync(60_000);
    await screen.findByText('6 of 8 within cadence');
    expect(screen.getByText('2 overdue · 3 days in a row')).toBeTruthy();
    expect(screen.getByText('Cal')).toBeTruthy();
    expect(screen.queryByText('Load more')).toBeNull();
    expect(meetingRequests).toHaveLength(1);
  });
});
