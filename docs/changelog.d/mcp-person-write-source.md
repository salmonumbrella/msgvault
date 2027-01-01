### Bug fixes

- MCP assistants can no longer mark profile additions or attribute values as
  user-entered to bypass address book review. `patch_person_record` and
  `set_person_attribute` now save these values as `enrichment`.
