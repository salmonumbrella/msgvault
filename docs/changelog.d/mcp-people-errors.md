### Bug fixes

- MCP `get_person_relationship` now says when a person has no relationship instead of returning an internal error. It, `list_relationships`, and `search_people` also say when to retry, when the analytics cache needs a rebuild, and that they don't work on PostgreSQL or with `engine = "sql"`.
