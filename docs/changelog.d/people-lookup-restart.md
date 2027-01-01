### Bug fixes

- If msgvault stops during a people lookup, later scheduled lookups no longer get stuck on that person, and lookups the provider had already accepted are no longer given up because of it. Archives that are already stuck recover at the next start.
