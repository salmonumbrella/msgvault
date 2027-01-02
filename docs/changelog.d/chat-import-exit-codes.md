### Bug fixes

- `import-whatsapp` database imports, `import-signal`, `import-messenger`, and `import-slackdump` now exit 1 when they finish with errors. Before, they printed the error count and still exited 0. Missing media still exits 0.
- `import-messenger` now counts unreadable conversations, messages with unreadable dates, and attachment files it cannot store as errors. It stops if a folder that holds conversations, such as `inbox`, cannot be read.
