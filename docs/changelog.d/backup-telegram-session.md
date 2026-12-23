### Bug fixes

- `backup create --include-tokens` now skips active and pending Telegram sessions. After restoring, run `msgvault add-telegram` for each Telegram account.
