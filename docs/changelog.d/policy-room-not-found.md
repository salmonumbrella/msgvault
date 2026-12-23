### Bug fixes

- `policy set` and `policy reset` now identify the missing room and source, point to `msgvault policy list`, and exit with code 4. Invalid source IDs and tiers exit with code 3 before contacting the daemon.
