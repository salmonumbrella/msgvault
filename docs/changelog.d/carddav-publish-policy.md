### New features

- CardDAV sync can publish every saved person to your write-target address book, including people you add later. Turn it on with `msgvault carddav books set-role <book-id> --write-target --subscribed --lookup-source --publish-policy all`. To keep someone off, run `msgvault person unpublish <id>`; repeat it for anyone you unpublished before upgrading. See [Publish everyone automatically](usage/people-carddav.md#publish-everyone-automatically).
