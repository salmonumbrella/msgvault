### New features

- Email tag writes and Gmail archive requests return durable receipts. Supply
  `action_key` through the API or MCP to recover lost responses. The CLI prints
  a generated key when it can identify an email target and you omit
  `--action-key`. Applied actions
  replay without another provider write. Unknown actions first read the
  provider state.
