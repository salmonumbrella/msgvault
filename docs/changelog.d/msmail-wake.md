### Improvements

- Microsoft 365 and Outlook.com Graph mail accounts can check for folder changes every minute and prompt an incremental sync without a public webhook. Set `msmail_source_ids` under `[email_push]` and restart the daemon.
