### Improvements

- After a full, unfiltered read, `import-imessage` marks messages reported as
  deleted, messages in deleted chats, and fully unsent messages. They leave
  default search results and become eligible for `msgvault gc`. Filtered and
  resumed imports never mark deletions. Any import clears the mark when it
  sees the message live again.
