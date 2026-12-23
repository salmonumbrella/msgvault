### Bug fixes

- MCP `get_person_relationship` now explains when a contact has no relationship history. It joins `list_relationships` and `search_people` in explaining when to retry, when to rebuild the analytics cache, and when the archive’s analytics engine cannot run the tool.
