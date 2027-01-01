### New features

- Save Ask questions across devices with `POST /api/v1/people/ask/history`.
  Only questions sent there are saved. The server keeps the latest result
  count, time and run count for each question. Pin questions to keep them
  beyond the 500 most recent unpinned ones, or clear history including pins.
