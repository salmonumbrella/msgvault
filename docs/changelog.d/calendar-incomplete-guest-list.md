### Bug fixes

- When Google returns only part of an event's guest list, `calendar update` now refuses `--add-attendee`, and refuses `--scope future` updates that would copy the partial list to a new series. Before, either could drop the guests Google left out. For a `--scope future` update, you can pass the whole guest list with `--attendees`.
