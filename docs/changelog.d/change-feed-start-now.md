### New features

- Use `start=now` on the [message change feed](api-server.md#get-apiv1messageschanges) with API schema 9.1.0 or later
  or `{"start":"now"}` with MCP `list_changes` to follow new changes without
  reading the archive first.
