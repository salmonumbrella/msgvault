### New features

- **List recent chats and open one from the CLI.** `msgvault chat list` shows chats from messaging sources by latest activity, one page at a time, with each chat's conversation ID. `msgvault thread show --conversation ID` opens that chat without a message ID. Both cover chats, not email, and need the owner's credentials and a SQLite archive.
- **Names for untitled direct chats.** Untitled direct chats now show the other person's name in the CLI, TUI and Web UI chat lists.
