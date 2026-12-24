### Bug fixes

- PST import now saves an attached email as `attached-message.eml` instead of an unnamed 8-byte file. If the attached email alone exceeds the size limit, msgvault keeps its text when it fits without its files. If the complete forward exceeds the limit, msgvault drops attached emails first and keeps the text and other files if they fit. The summary reports missing attachments and attached items saved only as text. Importing the same PST file again normally doesn't add attached emails to messages already in your archive.
