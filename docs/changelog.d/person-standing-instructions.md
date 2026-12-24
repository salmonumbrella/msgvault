### New features

- People profiles have a Standing instructions field for how someone wants to be addressed or contacted, such as "Call me Vee" or "Text, don't call". Assistants see the entries in `get_person_profile`; sweeps and enrichment never write to the built-in field. An entry is a preference, not permission to send. If an archive already has a custom `standing_instructions` field, that field and its values stay intact and the system field appears as `Standing instructions (system)`.
