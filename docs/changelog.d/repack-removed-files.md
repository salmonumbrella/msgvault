### Bug fixes

- `msgvault attachment repack` now reclaims space even in new or small
  packs when more than half the files are unused. It continues past damaged
  content and reports progress and any unused data it can measure.
