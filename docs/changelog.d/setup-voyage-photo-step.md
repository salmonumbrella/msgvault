### Bug fixes

- With a Voyage key on a new archive, `msgvault setup providers` no longer tells you to run `msgvault multimodal probe`, which failed because photo search runs on your computer by default. To use Voyage for photos, set `vector.multimodal.provider = "voyage"` first. The probe's error now names that setting. With it set, the probe no longer fails with "policy admits no media kind". Setup also no longer replaces the text search schedule for photos with every 15 minutes. Photo search on your computer follows the text search schedule unless you set one for photos.
