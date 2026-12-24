### Bug fixes

- MCP `search_message_bodies` no longer sets `matches_truncated` just because the excerpt is shorter than the message.
- On SQLite, `search_message_bodies` returns only `matches_truncated`, with no excerpt, for message bodies over 64 KiB. Searches with few results used to show excerpts for bodies up to 1 MiB.
