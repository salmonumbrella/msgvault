### Bug fixes

- `export messages` and the MCP tool `export_person_messages` now reject blank
  source and message type filters. Scripts that passed a blank filter to
  include everything must omit it instead.
