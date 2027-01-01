### Bug fixes

- When Claude Code reads a guide with `msgvault_skills`, it now gets the whole guide. Previously, it got only the title and summary. `msgvault_skills` no longer returns `structuredContent` or declares an output schema, including for the list; scripts that read `skills` there should read the text result instead.
