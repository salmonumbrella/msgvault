### Bug fixes

- `msgvault logs --run-id` now skips plain text and unreadable startup lines from older logs. New startup lines appear under `--level info` and carry the configured log level in `log_level`.
