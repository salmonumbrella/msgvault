### Bug fixes

- `import-mbox` now imports ZIP files made on a Mac by skipping their `__MACOSX` folders and `._*` metadata files. An empty MBOX file no longer stops the import, and the error for an invalid MBOX file in a ZIP names that file.
