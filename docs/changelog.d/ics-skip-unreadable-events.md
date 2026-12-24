### Bug fixes

- `msgvault import ics` skips and reports events with values it cannot
  interpret, imports the other events, and exits with an error. A malformed
  content line or invalid component structure still rejects the whole file.
  The command also reads consecutive calendars in one file and treats all-day
  events with matching start and end dates as one day.
