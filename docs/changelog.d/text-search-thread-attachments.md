### Bug fixes

- Searching text messages through the HTTP API (`GET /api/v1/text/search`) now returns each message's `source_conversation_id` and real `attachment_count`. They were always empty and `0` before.
