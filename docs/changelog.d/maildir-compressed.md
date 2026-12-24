### Bug fixes

- `import-maildir` now reads messages that Dovecot saved compressed with gzip or
  zstd. If an earlier version archived yours as unreadable, import the Maildir
  again to add readable copies. The unreadable ones stay until you remove them.
