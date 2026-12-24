### Bug fixes

- `msgvault export attachments` no longer fails with "invalid content hash" when your media settings kept a file out of the archive. It lists the file with the reason and setting, such as `skipped: video.mov: not archived, over the size limit (max_media_mb, where the source has that setting)`, and succeeds. Files that failed to download or are pending, unavailable, or damaged still make it fail.
