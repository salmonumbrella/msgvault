### Upgrade notes

- Slack sync policy changed. Unlimited incremental syncs now refresh edits
  and reactions from the last seven days and mark messages missing from
  complete live listings as deleted at the source. Marked messages leave
  default search and remain archived unless purged. Set
  `[slack].edit_rescan_window` to change the lookback. `--maintenance`
  widens it to at least 30 days.
