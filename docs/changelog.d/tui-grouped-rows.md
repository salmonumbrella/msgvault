### Bug fixes

- Opening a row in a searched Email group in the TUI now lists the messages that row counted, including matches found only in message bodies and in collections with several accounts. `d` and `D` in that list stage only those messages. Previously, the list could be empty.
- Pressing `t` in the TUI's Time view now clears the selected rows, so `d` stages the highlighted year, month, or day instead of one selected before the change.
