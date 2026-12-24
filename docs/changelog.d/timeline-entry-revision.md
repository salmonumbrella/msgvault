### Improvements

- Agents and scripts reading the timeline as JSON can now skip entries they have already read and see how much an entry leads to before opening it. Each entry has a `revision` that changes only when its own content does, and each `open` target gives its size in `messages` or `bytes`.
