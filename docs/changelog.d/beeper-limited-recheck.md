### Bug fixes

- After a gap between Beeper syncs, `source beeper sync --limit` could miss edits to older messages. A later sync now checks for those changes after catching up on older messages, even if no new messages arrive.
