### Bug fixes

- `archive-remote-images` now stops with `source 999: source not found` when `--source-id 999` matches no source, instead of finishing with 0 messages and 0 errors. It also tells you when the source you chose, such as a chat account, has no email to scan.
