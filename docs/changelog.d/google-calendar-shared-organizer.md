### Bug fixes

- On Google calendars other than your primary one, events are no longer marked as sent by you only because that calendar is their organizer. Events you created there with the synced account are still marked as sent by you. To correct events archived earlier, run `msgvault sync-calendar <account> --full --noresume --calendar <calendar-id>` for each archived calendar other than your primary one, adding any `--after` or `--before` dates you normally use. Cancelled events, events outside those dates, and events Google no longer returns keep the old mark.
