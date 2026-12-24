### Bug fixes

- Calendar events in Outlook's "Customized Time Zone" now import at the right time when the zone has a fixed UTC offset or uses the yearly daylight saving rules Outlook writes. Before, they failed with "unknown time zone". Events from invitations in email you already archived are added on the next sync or import of that mail account, and missing CalDAV events on the next CalDAV sync. If an `.ics` file failed before, import it again.
