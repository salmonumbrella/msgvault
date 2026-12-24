### Bug fixes

- `msgvault search --include-cold` now finds messages in cold rooms by sender
  with `from:`, leaves them out with `-from:`, and shows who sent them in the
  `FROM` column. Before, `from:` found nothing there and `FROM` was empty.
