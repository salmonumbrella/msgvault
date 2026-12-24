### Bug fixes

- PostgreSQL archives now support `deduplicate --dry-run`. To merge duplicates, back up the database with `pg_dump` first, then run `deduplicate --no-backup`.
