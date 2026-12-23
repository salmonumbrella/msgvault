### Bug fixes

- Atom feed items now keep the name and profile URL of every author in the
  message's metadata, not only the first author as the sender. A republished
  entry with no author of its own now comes from the author named in its
  `source` element instead of the enclosing feed's author.
  Items already archived keep the sender and metadata they were stored with,
  even after `msgvault source feeds sync --full`.
