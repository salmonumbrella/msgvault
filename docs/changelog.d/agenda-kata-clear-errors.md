### Bug fixes

- `person agenda edit` and `unlink` accept `project#ref` even after a task moves,
  with Kata v0.21.0 or later. Agenda commands flag malformed refs. `unlink`
  reports links to another person.
- Kata and agenda commands explain when the integration is disabled, Kata is
  too old, or msgvault can't find Kata locally. `kata link` and
  `person agenda link` mark closed issues.
