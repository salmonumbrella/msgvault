### Bug fixes

- iMessages of yours that Messages shows as "Not Delivered" no longer count as your reply in open loops or as last contact. They stay in the archive and in search. The next full read corrects messages already imported: the first scheduled import each day, or `msgvault import-imessage` without `--after`, `--before`, or `--limit`.
