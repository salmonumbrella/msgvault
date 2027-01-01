import { fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import { createAPIClient } from '../../api/client';
import type { PulseResponse } from '../../api/generated/models';
import { overduePerson } from '../../directory/entity-data.test-support';
import PulseWorkspace from './PulseWorkspace.svelte';

const person = (id: number, display_name?: string) => overduePerson(id, display_name, 22);

const birthday = { person_id: 1, display_name: 'Ada', date_kind: 'birthday', on: '2027-01-08', days_until: 7 };
const coverage = { total: 3, no_list: 1, scheduled: 2, overdue: 1, unknown: 0 };
const pulse: PulseResponse = {
  today: '2027-01-01', timezone: 'UTC', cadence_coverage: coverage,
  dates: [birthday, { ...birthday, person_id: 2, display_name: 'Bo', on: '2027-01-09', days_until: 8 }],
  people: [person(3)],
};
const firstPage = {
  ...pulse, dates: [], people_next_cursor: 'next+page',
  cadence_coverage: { ...coverage, overdue: 2 },
};

function setup(respond: (url: URL) => Response | Promise<Response> = () => Response.json(pulse)) {
  const requests: Request[] = [];
  const client = createAPIClient(async (input) => {
    const request = input as Request;
    requests.push(request);
    return respond(new URL(request.url));
  });
  const navigation = {
    onOpenPerson: vi.fn(), onOpenTimeline: vi.fn(), onOpenSources: vi.fn(), onOpenPeople: vi.fn(),
  };
  const view = render(PulseWorkspace, { client, ...navigation });
  return { ...view, ...navigation, requests };
}

const button = (name: string | RegExp) => screen.getByRole('button', { name });
const failed = () => Response.json({ error: 'unavailable' }, { status: 503 });

describe('Pulse workspace', () => {
  afterEach(() => { vi.useRealTimers(); });

  it('uses the daemon day and lists dates through day seven before overdue people', async () => {
    vi.useFakeTimers({ toFake: ['Date'], now: new Date('2030-06-01T12:00:00Z') });
    const { onOpenPerson } = setup();
    await screen.findByRole('heading', { name: 'Friday, January 1, 2027' });
    expect(screen.getByText('1 overdue · 1 birthday this week')).toBeTruthy();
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

  it('keeps Timeline available when both groups are empty', async () => {
    const { onOpenTimeline } = setup(() => Response.json({
      ...pulse, dates: [], people: [], cadence_coverage: { ...coverage, overdue: 0 },
    }));
    await screen.findByText('All caught up');
    expect(screen.getByText('Nothing due today')).toBeTruthy();
    expect(screen.queryByRole('list')).toBeNull();
    await fireEvent.click(button('Open Timeline'));
    expect(onOpenTimeline).toHaveBeenCalledOnce();
  });

  it('leaves an empty Catch up out and qualifies the empty day with who has no due date', async () => {
    setup(() => Response.json({
      ...pulse, dates: [], people: [], cadence_coverage: { ...coverage, scheduled: 0, overdue: 0, unknown: 3 },
    }));
    await screen.findByText('3 people on a contact list have no due date yet.');
    expect(screen.queryByRole('heading', { name: 'Catch up' })).toBeNull();
    // The day line under the date, and the empty line in the body.
    expect(screen.getAllByText('Nothing due today')).toHaveLength(2);
    expect(screen.queryByText('All caught up')).toBeNull();
    expect(screen.queryByRole('list')).toBeNull();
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

  it('appends a directory page and keeps the loaded rows until the day changes', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let finishPage!: (response: Response) => void;
    const page = new Promise<Response>((resolve) => { finishPage = resolve; });
    let today = firstPage.today;
    const { requests } = setup((url) => url.pathname === '/api/v1/pulse' ? Response.json({ ...firstPage, today }) : page);
    await screen.findByText('2 overdue');
    expect(screen.queryByText('Birthdays and dates')).toBeNull();
    button('Load more').focus();
    await fireEvent.click(button('Load more'));
    // Natively disabling it would drop keyboard focus, and a second press requests nothing.
    expect(button('Loading…').getAttribute('aria-disabled')).toBe('true');
    await fireEvent.click(button('Loading…'));
    expect(requests).toHaveLength(2);
    const url = new URL(requests[1]!.url);
    expect(url.pathname).toBe('/api/v1/people/directory');
    expect(Object.fromEntries(url.searchParams)).toEqual({ cadence: 'overdue', sort: 'most_overdue', cursor: 'next+page' });
    // A person whose due date moved between the two requests is sent again.
    finishPage(Response.json({ people: [person(3), person(4, 'Cal')], cadence_coverage: { ...coverage, overdue: 3 } }));
    await screen.findByText('Cal');
    // The day line counts from the latest page.
    expect(screen.getByText('3 overdue')).toBeTruthy();
    expect(screen.getAllByRole('listitem').map((row) => row.textContent)).toMatchObject([
      expect.stringContaining('Unnamed person'), expect.stringContaining('Cal'),
    ]);
    expect(screen.queryByText('Load more')).toBeNull();
    // The button is gone, so focus waits on the row before the new ones.
    expect(document.activeElement).toBe(button(/Unnamed person/));
    await vi.advanceTimersByTimeAsync(60_000);
    expect(requests).toHaveLength(3);
    expect(screen.getByText('Cal')).toBeTruthy();
    today = '2027-01-02';
    await vi.advanceTimersByTimeAsync(60_000);
    await screen.findByRole('heading', { name: 'Saturday, January 2, 2027' });
    expect(screen.queryByText('Cal')).toBeNull();
    expect(button('Load more')).toBeTruthy();
  });

  it.each(['Try again', 'the next refresh'])('keeps the rows when a later page fails, then starts at page one on %s', async (recovery) => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let pages = 0;
    const { requests } = setup((url) => {
      if (url.pathname === '/api/v1/pulse') return Response.json(firstPage);
      return ++pages === 2 ? failed() : Response.json({ people: [person(4, 'Cal')], next_cursor: 'third' });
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
    await vi.waitFor(() => expect(screen.queryByText('Cal')).toBeNull());
    expect(screen.queryByText('Could not load more people')).toBeNull();
    await fireEvent.click(button('Load more'));
    await screen.findByText('Cal');
    expect(new URL(requests.at(-1)!.url).searchParams.get('cursor')).toBe('next+page');
  });

  it('shows page one when Try again follows a refresh that failed after Load more', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let loads = 0;
    setup((url) => {
      if (url.pathname !== '/api/v1/pulse') return Response.json({ people: [person(4, 'Cal')] });
      return ++loads === 2 ? failed() : Response.json(firstPage);
    });
    await fireEvent.click(await screen.findByRole('button', { name: 'Load more' }));
    await screen.findByText('Cal');
    await vi.advanceTimersByTimeAsync(60_000);
    await screen.findByText('Could not load Pulse');
    await fireEvent.click(button('Try again'));
    await vi.waitFor(() => expect(screen.queryByText('Cal')).toBeNull());
    expect(screen.queryByText('Could not load Pulse')).toBeNull();
    expect(button('Load more')).toBeTruthy();
  });

  it('holds Load more, focus and all, while a refresh runs and after it fails', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const refreshes: ((response: Response) => void)[] = [];
    let loads = 0;
    const { requests } = setup((url) => {
      if (url.pathname !== '/api/v1/pulse') return Response.json({ people: [person(4, 'Cal')] });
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
    const dates = [birthday, { ...birthday, person_id: 2, display_name: 'Bo' }, { ...birthday, person_id: 5, display_name: 'Cy' }];
    const people = [person(6, 'Al'), person(3, 'Bo'), person(4, 'Cal')];
    const { onOpenPerson } = setup(() => Response.json({
      ...pulse, dates: left ? dates.slice(1) : dates, people: left ? people.slice(1) : people,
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
    let attempt = 0;
    setup(() => ++attempt === 2 ? failed() : Response.json({
      ...pulse, today: attempt === 1 ? pulse.today : '2027-01-02',
    }));
    await screen.findByText('Ada');
    await vi.advanceTimersByTimeAsync(60_000);
    expect(attempt).toBe(1);
    hidden.mockReturnValue(false);
    await vi.advanceTimersByTimeAsync(60_000);
    await screen.findByText('Could not load Pulse');
    expect(screen.getByText('Ada')).toBeTruthy();
    await fireEvent.click(button('Try again'));
    await screen.findByRole('heading', { name: 'Saturday, January 2, 2027' });
  });

  it('aborts a pending load when leaving Pulse', () => {
    const { requests, unmount } = setup(() => new Promise(() => {}));
    expect(screen.getByText('Loading Pulse…')).toBeTruthy();
    unmount();
    expect(requests[0]!.signal.aborted).toBe(true);
  });
});
