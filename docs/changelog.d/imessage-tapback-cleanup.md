### Improvements

- Preview standalone reactions from older iMessage imports with `msgvault import-imessage --clean-tapbacks`. Add `--apply` to record reactions and hide matching messages from search and counts. Use the printed `--undo` command to restore them. Archive schema version 73 prevents older versions of msgvault from purging these messages. Upgrade embedded readers before opening an upgraded archive.
