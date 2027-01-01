---
last_edited: 2027-01-01
title: Pulse
description: See whose birthday is coming up, who to catch up with, and how well you keep in touch.
---

Pulse is a page in the Web UI for the start of your day. It shows the birthdays
and other dates coming up in the next week, and the people you meant to keep in
touch with but haven't. Cards show how you are doing overall and what comes
next. Pulse is on unreleased `main`, not in the latest release.

## Open Pulse

Select **Pulse** at the top of the sidebar, or add `?workspace=pulse` to your
Web UI address and bookmark it. msgvault still opens on **Messages**.

The heading is today's date. The line under it counts what is on the page, such
as "3 overdue · 2 birthdays this week". Here, "this week" means today and the
next seven days. It can end with your [streak](#streak).

Select a row to open that person. In **Up next**, you can also move
between rows with `j` and `k`, the arrow keys, or `Home` and `End`, and press
`Enter` to open one.

## Up next

**Up next** has two groups. A group with nothing in it is left out.

### Birthdays and dates

This group lists birthdays, anniversaries, and other yearly dates saved on
people's profiles, from today through seven days ahead, nearest first.

- A date needs a month and a day. The year is optional.
- February 29 shows on February 28 in years without a leap day.
- If you enter a date of death for someone, their birthday and anniversary no
  longer appear. Other dates you saved for them still do.

### Catch up

This group lists people you have been out of touch with for longer than their
contact list allows, most overdue first. List A, for example, means every 21
days. [Put people on a contact list](people.md#keep-in-touch-with-contact-lists)
to see them here.

Each row says how far past due the person is, such as "2 months past due".
Select **Load more** to see more people when the list is long.

There is nothing to log. Last contact comes from the messages, chats, and
meetings in your archive, so someone leaves the list after you are in touch
again and msgvault has archived it. A message that someone else sent to both of
you doesn't count.

## Activity

**Activity** has one square per day for the last 12 calendar weeks, ending
today. Busier days are darker. Each square gives its date and counts, such as
"Wed, Sep 16: 2 emails, 1 meeting". The line under the grid compares the last
four weeks with the four before.

These count, once each, however many saved people took part:

- a message you sent to a saved person, or one they sent to you
- a meeting with a saved person that you or they organized, once it has started

A repeating meeting counts on each day it was held, and a recorded meeting
counts once. Repeats that can't be read aren't counted.

If your calendar has too many repeating meetings to read, such as more than 2,000
series in those weeks, the card says so instead and there is no streak.

Messages and meetings you send to more people than
[`max_direct_counterparts`](../configuration.md#activity) don't count. Neither
do conversations whose [archive tier](../configuration.md#conversation-archive-tiers)
isn't `full`.

### Streak

The line under the date shows how many days in a row you wrote to a saved
person, such as "12 days in a row". It appears from two days. Until you write
today, it counts up to yesterday. Messages you receive and meetings don't add
to it.

## Keeping up

**Keeping up** shows how many of the people on a contact list you are in touch
with often enough, such as "28 of 42 within cadence". The bar has three parts:

- **Within cadence**: not past due.
- **Overdue**: the people in **Catch up**. Select "11 to catch up" to go there.
- **No contact yet**: on a contact list, but with no due date yet.

Select a name under the bar to open **People** with that filter. That list can
be shorter than the count, because it holds only people with archived messages.
While due dates are being updated, **Within cadence** and **Overdue** in People
can be shorter still, or empty, and **No contact yet** longer.

If nobody is on a contact list, select **Choose people** to pick some.

## Coming up

**Coming up** shows what follows **Up next**:

- **Meetings in the next 48 hours**, at most 10. Select one to open it.
- **Birthdays and dates** from 8 to 14 days ahead. Select one to open the person.

If meetings can't be loaded, the card says so and offers **Try again**. If some
recurring meetings can't be read, it says that meetings may be missing.

## If someone is missing from Catch up

Catch up needs to know when you were last in touch. A background job works that
out every hour by default, and after syncs and imports. Until it has, someone
you just saved can be missing.

Saving or deleting a person makes the job re-read your archive, which can take
many passes if the archive is large. Meanwhile, Catch up uses the last dates it
worked out, and a line on the page says that due dates are being updated. Someone
you just contacted may still show, and **People** can show fewer overdue people
than Pulse. The line goes away by itself when the job is done. To run the job
now:

```bash
msgvault activity build
```

If the person is still missing, check that they are on a contact list and that
your archive has a message, chat, or meeting with them. A line below the groups
says how many people on a contact list have no due date yet.

## Which day is today

Pulse, including its meeting times, uses the daemon's clock and the time zone
set by `timezone` under [`[activity]`](../configuration.md#activity), not your
browser's. The default is UTC, so the date can change before or after your own
midnight until you set it.

The page updates every minute while it is visible. Meetings are the exception:
they are read when you open Pulse and don't change on that refresh.

After you select **Load more**, Catch up starts again at its first page when the
day changes, the number overdue changes, or due dates finish updating. Opening a
person and coming back also returns you to the first page.

Open loops and the rest of your meetings are in
[Timeline](../web-ui.md#timeline). Select **Open Timeline** at the bottom of the
page to see them.
