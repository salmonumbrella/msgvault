### Bug fixes

- Running `msgvault setup providers --embedding-server` again keeps a message index that already matches and embeds only the messages it is missing, instead of embedding the whole archive again.
