### Bug fixes

- After a gap between Beeper syncs, `source beeper sync --limit` could miss edits to older messages. The next sync now checks for those changes even if no new messages arrive.
