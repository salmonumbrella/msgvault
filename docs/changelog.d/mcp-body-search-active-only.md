### Bug fixes

- MCP `search_metadata` and `search_message_bodies` no longer return messages deleted from their source, so they cannot crowd current messages out of a page. To search deleted messages, use `msgvault search receipt --deletion-scope deleted`, or `any` to include both.
