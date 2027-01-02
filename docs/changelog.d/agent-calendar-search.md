### Bug fixes

- Agent tokens without `calendar.event.read` no longer see calendar events in
  search results, message lists, threads, the timeline, counts or the change
  feed over the API or MCP. Event-only threads return `404` (not found).
  Reading an event as a single message still returns `403`.
