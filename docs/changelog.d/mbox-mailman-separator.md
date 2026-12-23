### Bug fixes

- `import-mbox` now imports the monthly text files from a Mailman 2 mailing list, which hide addresses as `ann at example.org`, and records that sender as `ann@example.org`. Lists in other languages, which write a line such as `ann en example.org`, import too, but their messages show no sender. Previously a file with only such addresses stopped with `no "From " separators found`. Unpack a `.txt.gz` file before importing it.
