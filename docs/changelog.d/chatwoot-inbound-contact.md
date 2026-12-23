### Bug fixes

- With `self_agent_ids` set, customers' public Chatwoot messages and incoming calls now update their last inbound and last contact dates, even before you reply. To correct dates for messages you already archived, run `msgvault activity build --backstop` once.
