### Improvements

- MCP checks message, conversation, person, draft, and deletion row IDs before
  approval or writing. Look up pasted IDs first and repeat the lookup after
  reconnecting. HTTP clients must reuse the connection and pass the returned
  `id_context` on later calls, including confirmation retries.
