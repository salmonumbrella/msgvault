### Bug fixes

- `msgvault import ics` keeps readable events and reports each skipped event
  before exiting with an error. It also reads consecutive calendars in one
  file and treats all-day events with matching start and end dates as one day.
