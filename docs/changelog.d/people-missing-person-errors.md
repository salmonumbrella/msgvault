### Bug fixes

- `person relationship list`, `person brief history`, `loops list --person`, and `person tiers explain` now say the person was not found and exit with code 4 when the ID doesn't exist or was merged into another person. Previously the first three showed an empty list, and `person tiers explain` reported an internal error. The matching API lists now return 404.
