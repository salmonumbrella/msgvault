### Bug fixes

- `add-hex` and `sync-hex` now fail and name the full path when the `meetings_dir` you set in `[[hex]]` does not exist, instead of reporting success with no meetings. A relative `meetings_dir` now always resolves against the config directory. A missing default folder still counts as empty.
