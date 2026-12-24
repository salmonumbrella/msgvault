### Improvements

- Email import and sync now list the files Outlook packs inside `winmail.dat`, next to `winmail.dat` itself. You can find them by name, such as `filename:budget.pdf`, and open or export them like any other attachment. Existing mail isn't automatically rescanned. To add these files to a saved Gmail message, run `msgvault repair-derived --attachment-message <message-id> --source-id <source-id>`.
