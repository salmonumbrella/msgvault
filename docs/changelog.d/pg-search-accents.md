### Bug fixes

- PostgreSQL full-text search now ignores accents on Latin letters, so `reunion` finds `Réunion` and `resume` finds `résumé`. Older entries are reindexed in the background after the upgrade, so results can be incomplete until that finishes.
