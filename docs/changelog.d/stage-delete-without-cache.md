### Bug fixes

- `msgvault deletion stage <query>` now works on PostgreSQL archives and on SQLite archives with `engine = "sql"` under `[analytics]`. It used to stop with an error about a missing analytics cache.
