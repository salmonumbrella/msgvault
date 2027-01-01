### Bug fixes

- Local `backup create` now honors `MSGVAULT_BACKUP_REPO` in your shell, even when the daemon is already running. If you set the variable only in the daemon's environment, set it in your shell, configure `[backup].repo`, or pass `--repo`.
- With a remote daemon, `backup create` names the server that stores the snapshot. `backup init` and `backup list` say they use a repository on this machine.
- `create-subset` now refuses to write through a remote daemon. Run `msgvault --local create-subset` on the daemon host.
