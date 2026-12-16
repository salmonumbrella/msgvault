### Bug fixes

- Sync each Beeper account to find direct rooms inside merged chats in
  `get_person_messaging_routes`. Use the chosen room ID with `message send --to`.
  The merged container remains unavailable as a send target.
