### Bug fixes

- If a CardDAV conflict or address book changes while the page is open, the web app asks you to review the change before resolving the conflict, publishing or removing a contact, or saving book roles. Scripts can pass `--expected-review-revision` to `msgvault carddav conflicts resolve` to check the comparison they read.
