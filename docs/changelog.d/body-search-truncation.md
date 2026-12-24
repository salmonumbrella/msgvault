### Bug fixes

- MCP `search_message_bodies` no longer sets `matches_truncated` just because the excerpt is shorter than the message.
- On SQLite, `search_message_bodies` takes excerpts only from the first 64 KiB of a message body and always sets `matches_truncated` for longer bodies. If the only match comes later, there is no excerpt.
