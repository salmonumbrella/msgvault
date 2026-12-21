### Bug fixes

- Beeper and Chatwoot syncs now preserve archived messages when the same ID
  appears in a different conversation or with a different timestamp. Beeper
  pauses the account for re-anchoring, including during media backfill. Chatwoot
  reports an error for the affected
  conversation and continues syncing others.
