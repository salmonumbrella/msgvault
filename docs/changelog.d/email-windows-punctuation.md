### Bug fixes

- Email mislabeled as Latin-1 (ISO-8859-1) or US-ASCII now keeps Windows curly quotes, dashes, and `€` in subjects, sender and recipient names, and attachment names, except percent-encoded US-ASCII ones (`filename*=US-ASCII''…`). Latin-1 message text now keeps them too. Replies to such mail, even if already archived, show the right characters in the draft's subject and recipient names. Archived message text is corrected on the account's next sync or import, or when you run `msgvault repair-derived`. Archived subjects, names, and attachment names stay as they were.
