### Bug fixes

- CalDAV sync no longer leaves out events, or marks them deleted, when they are still on the server. Some servers, such as Robur, can report an existing event as missing when msgvault asks for several at once. msgvault now asks for each missing event again on its own before treating it as deleted. The next sync adds events that were left out and removes wrong deletion marks.
