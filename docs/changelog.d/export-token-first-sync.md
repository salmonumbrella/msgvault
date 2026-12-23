### Bug fixes

- `msgvault export-token` now tells you to run `msgvault sync-full <email>` on the server if the server has never completed a full sync of the account. Before, it said setup was complete, but scheduled daily syncs could not work until that first full sync.
