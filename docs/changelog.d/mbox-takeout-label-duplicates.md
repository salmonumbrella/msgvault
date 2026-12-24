### Bug fixes

- Importing a newer Gmail Takeout MBOX no longer adds a second copy of a message whose Gmail labels changed since the last import. The archived message stays as it was and gains the new labels, so search returns it once. If you imported mail with 0.19.3 or earlier, run `msgvault deduplicate` before importing a newer export, or relabeled messages can still be duplicated.
