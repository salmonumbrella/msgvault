### Bug fixes

- `msgvault export subset` now works after `msgvault deduplicate --collection` instead of stopping with an error. When a kept message has labels from a duplicate in another account, the subset keeps those labels and adds that account's address and any name you gave it in msgvault. It leaves out that account's sync settings and progress, other messages, and other labels.
