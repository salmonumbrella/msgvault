### Bug fixes

- Chatwoot private notes, system notices, automatic messages and failed sends
  no longer start or clear reminders or change contact dates. The next sync
  corrects archived messages. Each sync rechecks public replies marked `sent`
  for one day after creation and those marked `failed` for seven days after
  creation.
