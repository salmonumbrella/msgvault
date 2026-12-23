### New features

- **Go from a search hit to a person.** `msgvault search --json` now includes participant IDs in every mode, so you can pass one straight to `msgvault person promote`. Use `from_participant_id` for the sender, and `participant_id` in `to_participants`, `cc_participants`, and `bcc_participants` for recorded recipients.
