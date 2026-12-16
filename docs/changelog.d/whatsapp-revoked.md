### Bug fixes

- Importing an Android or Apple WhatsApp backup now records explicit deleted-for-everyone messages, including textless marked rows when first seen revoked. For existing matches, it removes text from previews and search while retaining original raw data and attachments. A later backup containing the live message restores its text; absence from a backup does not imply deletion.
