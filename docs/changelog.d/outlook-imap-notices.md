### Bug fixes

- **Stop archiving Outlook error notices as mail.** When Microsoft's mail server can't deliver a message over IMAP, sync no longer saves its "Retrieval using the IMAP4 protocol failed" notice in place of the message. Sync reports how many messages are missing and asks for them again each time. The next sync of each IMAP account also deletes notices saved by earlier versions. See [how to get the missing messages](/docs/troubleshooting/#undelivered-outlook-messages).
