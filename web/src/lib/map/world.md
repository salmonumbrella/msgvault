# World outline

`world.json` combines the public-domain 1:50m land polygons and country
boundaries from [Natural Earth v5.1.2](https://github.com/nvkelso/natural-earth-vector/tree/v5.1.2/geojson).
Download both files from that tag and verify their SHA-256 checksums.

- `ne_50m_land.geojson`, SHA-256 `e874b27a51d146452be360cafb3cc50c86001074a67d534113e6534682f9826b`
- `ne_50m_admin_0_boundary_lines_land.geojson`, SHA-256 `2faac4f6b34386f3d21b6e018cf151f241f00e5c936d44dd17d7d9bfb147fa48`

Run this command beside the downloads to round coordinates to two decimal
places and retain only the geometry.

```sh
jq -cn --slurpfile land ne_50m_land.geojson --slurpfile b ne_50m_admin_0_boundary_lines_land.geojson 'def r: if type=="array" then map(r) else (.*100|round)/100 end; def parts($one): if .type==$one then [.coordinates] else .coordinates end; {type:"FeatureCollection",features:[{type:"Feature",properties:{},geometry:{type:"MultiPolygon",coordinates:([$land[0].features[].geometry|parts("Polygon")]|add|r)}},{type:"Feature",properties:{},geometry:{type:"MultiLineString",coordinates:([$b[0].features[].geometry|parts("LineString")]|add|r)}}]}' > world.json
```

The result is 1,180,103 bytes with SHA-256
`3693a65bad982d76e0477602276d5398498d0693e108a8531633085b9cb850a7`.
