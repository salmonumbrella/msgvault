### Bug fixes

- Creating a person or editing a profile now rejects national phone numbers
  starting with zero that would fail to match messages. Enter the country code,
  for example `+44 20 7946 0958` instead of `020 7946 0958`.
  `msgvault sync-carddav` now reports how many synced numbers have this
  problem so you can correct them in your address book.
