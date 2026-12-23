### Bug fixes

- `msgvault logs --run-id` now skips plain text and shows startup lines only for the matching run, including in older logs. New startup lines appear under `--level info` and carry the configured log level in `log_level`.
