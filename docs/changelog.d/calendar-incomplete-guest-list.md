### Bug fixes

- `calendar update` now refuses `--add-attendee`, and `--scope future` updates that split a series without `--attendees`, when Google returns only part of the guest list. Before, either could drop the guests Google left out. Make the change in Google Calendar instead.
