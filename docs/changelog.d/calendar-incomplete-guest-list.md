### Bug fixes

- `calendar update --add-attendee` now refuses to change an event when Google returns only part of its guest list. Before, the update could remove the guests Google left out. Add the guest in Google Calendar instead.
