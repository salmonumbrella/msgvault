---
last_edited: 2027-01-01
title: Pulse
description: See whose birthday is coming up and who you have been out of touch with for too long.
---

Pulse is a page in the Web UI for the start of your day. It shows the birthdays
and other dates coming up in the next week, and the people you meant to keep in
touch with but haven't. It works from your archive alone, and no model is
called.

Pulse is on unreleased `main` and is not in the latest release yet.

## Open Pulse

Select **Pulse** at the top of the sidebar, or add `?workspace=pulse` to your
Web UI address and bookmark it. msgvault still opens on **Messages**.

The heading is today's date. The line under it counts what is on the page, such
as "3 overdue · 2 birthdays this week". Here, "this week" means today and the
next seven days.

Select a row to open that person. You can also move between rows with `j` and
`k`, the arrow keys, or `Home` and `End`, and press `Enter` to open one.

## Up next

**Up next** has two groups. An empty group is left out.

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

Each row says how far past due the person is, in days, then weeks, then months.
Part of a week or month is not counted, so 75 days reads "2 months past due".
Select **Load more** to see more people when the list is long.

There is nothing to log. Last contact comes from the messages, chats, and
meetings in your archive, so someone leaves the list after you are in touch
again and msgvault has archived it. A message that someone else sent to both of
you doesn't count.

## If someone is missing from Catch up

Saved people only appear when msgvault knows when you were last in touch. It
works that out in a background job that runs every hour by default, and after
syncs and imports.

Until that job catches up with a change, **Catch up** can be missing people.
Saving a new person is one such change, and it affects everyone on a contact
list, not only the person you saved.

A person on a contact list also has no due date while your archive holds no
message, chat, or meeting with them. In both cases **Catch up** says how many
people have no due date yet, for example "3 people on a contact list have no due
date yet." While that number is above zero, the page doesn't say "Nothing due
today" or "All caught up".

To update it now, run:

```bash
msgvault activity build
```

If the person is still missing, check that they are on a contact list and that
your archive has a message, chat, or meeting with them.

## Which day is today

Pulse uses the daemon's clock and the time zone set by `timezone` under
[`[activity]`](../configuration.md#activity), not your browser's. The default is
UTC, so the date can change before or after your own midnight until you set it.

The page checks for changes every minute while it is visible. It stops after you
select **Load more**, so that the list doesn't move while you read. Open Pulse
again to refresh it.

## Open loops, promises, and meetings

Pulse doesn't repeat these. Select **Open Timeline** at the bottom of the page to
see them in [Timeline](../web-ui.md#timeline).
