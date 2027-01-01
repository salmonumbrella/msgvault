---
last_edited: 2027-01-01
title: Pulse
description: See whose birthday is coming up and who you have been out of touch with for too long.
---

Pulse is a page in the Web UI for the start of your day. It shows the birthdays
and other dates coming up in the next week, and the people you meant to keep in
touch with but haven't. Pulse is on unreleased `main`, not in the latest release.

## Open Pulse

Select **Pulse** at the top of the sidebar, or add `?workspace=pulse` to your
Web UI address and bookmark it. msgvault still opens on **Messages**.

The heading is today's date. The line under it counts what is on the page, such
as "3 overdue · 2 birthdays this week". Here, "this week" means today and the
next seven days.

Select a row to open that person. You can also move between rows with `j` and
`k`, the arrow keys, or `Home` and `End`, and press `Enter` to open one.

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

Pulse uses the daemon's clock and the time zone set by `timezone` under
[`[activity]`](../configuration.md#activity), not your browser's. The default is
UTC, so the date can change before or after your own midnight until you set it.

The page updates every minute while it is visible. After you select **Load
more**, Catch up starts again at its first page when the day changes, the number
overdue changes, or due dates finish updating. Opening a person and coming back
also returns you to the first page.

Pulse doesn't repeat open loops or meetings. Select **Open Timeline** at the
bottom of the page to see them in [Timeline](../web-ui.md#timeline).
