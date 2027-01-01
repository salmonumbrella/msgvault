### New features

- The daemon can take backups on a schedule. Set `[backup] repo` and `schedule`, then restart the daemon. It checks each new snapshot, then removes older ones if `keep` is set, including ones you took yourself, and makes up for missed backups with one when it next starts. See [Scheduled backups](usage/backup.md#scheduled-backups).
- `msgvault backup create --json` prints the new snapshot's ID for scripts.
- `msgvault backup create` now waits up to 12 hours for a long import or other work holding the archive, instead of failing after about a minute.
