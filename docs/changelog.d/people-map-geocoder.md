### New features

- Show saved people at their street address on the people map. Name a geocoder, a server that turns addresses into map points, and allow msgvault to send it postal addresses with `geocoder_url` and `geocoder_consent` under [`[map]`](configuration.md#map). Lookups are off by default. `GET /api/v1/map/people` shows which pins came from the server and which addresses are waiting or weren't found.
