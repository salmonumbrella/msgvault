### Bug fixes

- When Claude Code reads a guide with `msgvault_skills`, it now gets the whole guide. Previously, it got only the title and summary. `msgvault_skills` no longer declares an output schema, and reading a guide no longer returns `structuredContent`; listing guides still does.
