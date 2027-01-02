### Bug fixes

- `person agenda edit` and `unlink` accept `project#ref`. Agenda commands flag
  malformed refs, and `unlink` reports when a task belongs to someone else.
- Kata and agenda commands explain when the integration is disabled, Kata is
  too old, or msgvault can't find Kata locally. `kata link` marks closed issues.
