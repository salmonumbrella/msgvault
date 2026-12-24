### Bug fixes

- PST import now saves an attached email as `attached-message.eml` instead of an unnamed 8-byte file. If including its files would exceed the size limit, msgvault keeps the email text when it fits and reports the omission. When another attached Outlook item, such as a meeting or contact, can't be saved, the import summary now says so. Importing the same PST file again normally doesn't add attached emails to messages already in your archive.
