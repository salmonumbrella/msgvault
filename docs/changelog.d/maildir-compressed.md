### Bug fixes

- `import-maildir` now reads messages that Dovecot saved compressed with gzip or
  zstd. If an earlier version archived yours as unreadable, import the Maildir
  again to add readable copies; the unreadable ones stay until you remove them,
  for example with `msgvault deletion purge --ids`.
