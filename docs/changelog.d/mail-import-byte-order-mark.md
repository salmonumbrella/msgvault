### Bug fixes

- `import-mbox`, `import-eml` and `import-maildir` now read files that start with an invisible byte-order mark, which Windows PowerShell can add when it saves a file. Before, `import-mbox` skipped the first message without an error, and the other two lost the message's first header, such as its sender. To add a skipped message, import the file again. To restore the sender of an `.eml` or Maildir message already archived without one, run `msgvault repair-senders --apply` instead.
