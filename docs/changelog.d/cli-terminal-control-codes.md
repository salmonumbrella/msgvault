### Bug fixes

- Text output from `show-message`, `list-accounts`, and `query --format table` no longer passes terminal control codes from archived text, such as a subject, sender, attachment name, or account name, to your terminal. Those codes could clear the screen or write to the clipboard. The two tables also collapse runs of whitespace inside a value to one space. JSON and CSV output are unchanged.
