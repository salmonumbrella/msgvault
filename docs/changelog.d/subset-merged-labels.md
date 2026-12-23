### Bug fixes

- `msgvault export subset` now works after `msgvault deduplicate --collection` instead of stopping with an error. The subset keeps labels a message took over from a duplicate in another account, and includes that account's address but not its other messages or labels.
