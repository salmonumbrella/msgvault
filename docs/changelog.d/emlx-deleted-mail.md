### Bug fixes

- `import-emlx` now marks mail you deleted in Apple Mail as deleted at the source when no undeleted copy remains. The mail stays archived but is hidden from search by default, and `msgvault gc` can purge it. To mark deleted mail you imported earlier, import the same directory once with `--full-reconcile`.
