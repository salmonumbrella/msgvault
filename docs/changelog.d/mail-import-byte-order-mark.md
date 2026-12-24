### Bug fixes

- `import-mbox` and `import-eml` now read files that start with an invisible byte-order mark, which Windows PowerShell can add when it saves a file. Before, `import-mbox` skipped the first message in such a file without an error, and `import-eml` lost the first header of the message, such as its sender. To add a message that `import-mbox` skipped, import the same file again. Importing an `.eml` file again does not add a second copy or repair one already archived without its sender.
