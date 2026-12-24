### Bug fixes

- PST import now saves an email attached to a message, with its own files, as `attached-message.eml`. It used to be saved as an 8-byte file without a name. When another attached Outlook item, such as a meeting or contact, can't be saved, the import summary now says so. Importing the same PST file again normally doesn't add attached emails to messages already in your archive.
