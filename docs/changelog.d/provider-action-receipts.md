### New features

- Email tag writes and Gmail archive requests return durable receipts. Supply
  `action_key` through the API or MCP, or `--action-key` with CLI `--json`, and
  keep it to recover lost responses. Applied actions replay without another
  provider write; unknown actions only read state before a later retry can write.
