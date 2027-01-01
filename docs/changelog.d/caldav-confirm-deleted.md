### Bug fixes

- CalDAV sync no longer leaves out events, or marks them deleted, when the server wrongly reports them missing in a group request. The next sync adds the missing events and removes wrong deletion marks.
