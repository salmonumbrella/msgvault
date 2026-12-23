### Improvements

- Preview standalone reactions from older iMessage imports with `msgvault import-imessage --clean-tapbacks`. Add `--apply` to record reactions and hide matching messages from search and counts. Reactions with attachments, such as stickers with images, stay visible. Use the printed `--undo` command to restore them. Archive schema version 74 prevents older versions of msgvault from purging these messages. Upgrade embedded readers before opening an upgraded archive.
