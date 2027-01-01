### Bug fixes

- Local `backup create` now uses `MSGVAULT_BACKUP_REPO` from the shell that runs it, even when the daemon is already running.
- With a remote server configured, `backup create` names the server it runs on. `backup init`, `list`, `verify`, and `restore` say they use a repository on this machine.
- `export subset` (formerly `create-subset`) now refuses to run with a remote server configured. Use `msgvault --local export subset` on the machine that holds the archive.
