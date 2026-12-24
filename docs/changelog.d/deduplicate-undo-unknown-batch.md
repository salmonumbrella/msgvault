### Bug fixes

- `msgvault deduplicate --undo` now exits with an error when the batch ID has nothing left to restore or cancel, such as a mistyped ID or a batch you already undid. It used to report `Restored 0 messages` and succeed.
- `msgvault deduplicate --undo` with a batch ID cut off at a hyphen no longer cancels the staged deletions of other batches whose IDs start the same way.
