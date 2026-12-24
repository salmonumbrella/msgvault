### Bug fixes

- CardDAV sync now retries failed edits and removals when the card’s version tag (ETag) is unchanged. Previously, these failures could create conflicts that required manual review.
