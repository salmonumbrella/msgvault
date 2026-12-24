### Bug fixes

- Email from Windows senders now keeps curly quotes, dashes, and `€` when the message is mislabeled as Latin-1 (ISO-8859-1) or US-ASCII. Previously, these characters turned invisible or became `�` in subjects, sender and recipient names, and attachment names, so a search like `subject:€5` missed the message. Latin-1 message text lost them too. To fix the text of mail you've already archived, run `msgvault repair-derived`. Its subjects, names, and attachment names stay as they were.
