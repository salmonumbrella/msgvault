### New features

- `msgvault backup prune --keep N` removes snapshots beyond the newest N and reclaims their space. Snapshots that a kept snapshot needs to restore stay. `[backup] keep` sets the default.
