### Bug fixes

- `msgvault import ics` skips and identifies events it cannot read,
  imports the rest, and exits with an error. It rejects the whole file if it
  cannot parse it as iCalendar or encounters an unsupported `METHOD`.
  The command also reads consecutive calendars in one file and treats all-day
  events with matching start and end dates as one day.
