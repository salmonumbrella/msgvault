### New features

- MCP agents can use `await_message` to wait up to 60 seconds for a new message from a person, in a conversation, or in reply to a specific message. Resume with the returned cursor after a timeout. The result flags sources without a running, queued, or soon scheduled sync.
