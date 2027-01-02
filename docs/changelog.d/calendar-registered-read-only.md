### Bug fixes

- `sync-calendar` and scheduled syncs now update every registered Google calendar, including read-only ones added with `--all-calendars`. Previously, they skipped those calendars without reporting it. The next sync brings them up to date.
