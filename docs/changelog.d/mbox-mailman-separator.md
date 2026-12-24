### Bug fixes

- `import-mbox` now imports a Mailman 2 mailing list's monthly text files that write addresses as `ann at example.org`, and saves that sender as `ann@example.org`. Previously a file with only such addresses stopped with `no "From " separators found`. If the list offers a `.txt.gz` file, unpack it with `gunzip` and import the `.txt` file.
