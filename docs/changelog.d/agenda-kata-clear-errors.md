### Bug fixes

- `person agenda edit` and `unlink` accept `project#ref` even after a task moves.
  Agenda commands flag malformed refs. `unlink` reports links to another person.
- Kata and agenda commands explain when the integration is disabled, Kata is
  too old, or msgvault can't find Kata locally. `kata link` marks closed issues.
