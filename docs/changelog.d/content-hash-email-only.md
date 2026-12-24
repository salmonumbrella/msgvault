### Bug fixes

- `msgvault deduplicate --content-hash` now compares only email, so it no longer hides different Google Voice texts from the same conversation file as copies of each other. To restore texts an earlier run hid, run `msgvault deduplicate --undo <batch-id>` with the ID of the batch that hid them. Undo restores everything in that batch.
