### New features

- Get map locations for saved people from their postal addresses with `GET /api/v1/map/people`, and find towns by name with `GET /api/v1/map/places`. Both use a built-in town list and send nothing to outside services by default. Addresses synced from an address book don't reach profiles yet, so the map doesn't use them.
