### Bug fixes

- `msgvault attachment repack` now packs eligible loose files first and
  reclaims space even in new or small packs when more than half the files
  are unused. It continues past damaged content and reports progress and
  any unused data it can measure.
