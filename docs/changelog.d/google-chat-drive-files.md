### Bug fixes

- Google Chat Takeout imports now add the title and link of each shared Drive file to the message text, so a message that only shares a file is no longer empty and you can find it by the file's title. A file the text already links to is not added again. Messages already imported stay as they were when you import the Takeout again. To add the files to them, run `msgvault remove-account you@example.com --type google_chat`, then import again. Removal is permanent, so do this only if you still have every Takeout part you imported.
