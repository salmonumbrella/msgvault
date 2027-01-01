### Bug fixes

- The background daemon's `serve.log` no longer grows without limit. It starts again at 50 MiB, even with file logging off, and msgvault keeps the five newest old files as `serve.log.1` to `serve.log.5`. Read them with `msgvault logs --all`.
