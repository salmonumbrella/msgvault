### Bug fixes

- Marking a Beeper chat cold no longer drops recent messages in other chats that share a participant from semantic search until the next embedding build, or sends their text to your embedding provider again. If a Voyage contextual index (`api_format = "voyage-contextual"`) is in use or being built, those chats' newest messages are still refreshed because that index includes participant names.
