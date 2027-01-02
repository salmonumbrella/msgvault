### Bug fixes

- `import-whatsapp` database imports, `import-signal`, `import-messenger`, and `import-slackdump` now exit 1 when they finish with errors. Before, they printed the error count and still exited 0. Missing media still exits 0.
- `import-messenger` now counts unreadable conversations and messages with unreadable dates as errors.
