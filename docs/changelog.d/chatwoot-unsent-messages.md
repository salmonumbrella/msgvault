### Bug fixes

- Chatwoot private notes, system notices, automatic messages and failed sends
  no longer start or clear reminders or change contact dates. The next sync
  corrects archived messages. Each sync rechecks public replies with a sender
  for one day after creation if marked `sent` and seven days if marked `failed`.
