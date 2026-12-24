### New features

- People sweeps can save what tracked people say about themselves in chats, such as "please call me Vee", in their exact words. Turn it on with `[people.sweep.observations]` and `msgvault person provider consent --observations --yes`, then run `msgvault person observations list <person-id>`. Statements the model marks sensitive are hidden unless you ask for them.
- Slack messages shared without a comment now start with a `Forwarded message` line, as Discord's do, so open loops no longer treat the shared text as the sharer's.
