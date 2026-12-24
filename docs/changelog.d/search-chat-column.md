### New features

- **See which chat a search hit is in.** Full-text `msgvault search` tables add a `CHAT` column with the conversation title, or `#` and the conversation ID for a chat without one, when any result on the page is not email. Each full-text `--json` result now includes `conversation_title` and `message_type`. Vector and hybrid search do not have the column or these fields.
