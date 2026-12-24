### Bug fixes

- Searching for emoji, such as `msgvault search 🎉`, now finds messages with them in the subject or preview. This also works in the TUI's deep search, the web app's Explore, and `/api/v1/search`. An emoji that appears only later in a long message can still be missed.
