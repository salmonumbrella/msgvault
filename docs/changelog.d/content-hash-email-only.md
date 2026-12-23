### Bug fixes

- `msgvault deduplicate --content-hash` now compares only email, so it no longer hides different Google Voice texts from the same conversation file as copies of each other. To restore texts an earlier run hid, run `msgvault deduplicate --undo <batch-id>` with the batch ID that run printed. This also restores the email copies it hid, so run `deduplicate` again to hide those.
