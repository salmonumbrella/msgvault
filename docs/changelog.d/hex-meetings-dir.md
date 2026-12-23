### Bug fixes

- `add-hex` and `sync-hex` now fail and name the full path when the `meetings_dir` you set in `[[hex]]` does not exist, instead of reporting success with no meetings. A relative `meetings_dir` now also resolves against the config directory when you do not pass `--config`. A missing default folder still counts as empty.
