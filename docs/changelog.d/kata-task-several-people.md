### New features

- **One Kata task on several people's agendas.** `msgvault person agenda link` now adds a person to a task that is already on someone else's agenda. Each agenda names the other people on the task, and `unlink` removes only the person you name. To file a new issue for several people, pass `person_ids` to `msgvault kata create`. A shared task has one list, so moving it to another list moves it for everyone on it.
