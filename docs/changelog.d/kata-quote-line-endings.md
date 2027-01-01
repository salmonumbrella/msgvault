### Bug fixes

- `msgvault kata evidence prepare` now finds a `quote` that runs over several
  lines when the stored message uses CRLF line endings, as most email does.
  Copy the text with plain newlines; the citation still covers the original
  stored text.
