### New features

- You can now read [open loops](usage/open-loops.md) past the first 200 and
  narrow them by kind, channel, age, account, or collection.
  `msgvault loops list`, `GET /api/v1/loops`, and the MCP `list_open_loops` tool
  return a cursor when more remain, and each loop in JSON shows how many days it
  has waited.
