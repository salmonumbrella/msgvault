### Bug fixes

- `msgvault meetings suggest` no longer counts you as a shared attendee in CalDAV, `.ics` and emailed events, and `calendar events --json` marks you there with `is_self`. Google and Outlook events now also recognise your other confirmed addresses, not only the calendar's own. An address confirmed for any of your accounts counts as you; add a missing one with `msgvault identity add`, and archived events follow without another sync. An agent limited to some accounts gets the mark only from addresses confirmed on those accounts.
