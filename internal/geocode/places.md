# Offline town coordinates

Derived from [GeoNames](https://www.geonames.org/), downloaded 2026-12-23
under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).
Download the three files from the [GeoNames dump](https://download.geonames.org/export/dump/)
and run from this directory with paths to the downloaded files.

```sh
go run ./cmd/gen-places cities1000.zip admin1CodesASCII.txt countryInfo.txt > places.tsv.gz
```

The compressed TSV starts with country and first-level region codes and names.
Town rows retain the main name, country and region key, latitude, longitude
and population. A different ASCII spelling gets its own primary row.
Only towns above 100,000 people include Latin-script aliases.
