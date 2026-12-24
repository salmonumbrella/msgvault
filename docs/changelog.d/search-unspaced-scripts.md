### Bug fixes

- Search now finds Chinese, Japanese, Thai, Lao, and Khmer words anywhere in a
  run of text, not only at its start. Existing archives are reindexed once in the
  background after the upgrade; until that finishes, searches in these scripts
  can miss older messages, including ones they found before. Syncs wait
  while the reindex runs. Other writes may fail with a busy error.
