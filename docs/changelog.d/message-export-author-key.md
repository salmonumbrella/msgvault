### New features

- **Tell senders apart in message exports.** `msgvault export-messages` now includes `author.key` for senders with a stored ID but no email or phone of their own. Use it rather than `address` to tell authors apart within a source, since relayed mail gives several authors one shared address.
