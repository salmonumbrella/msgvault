# Offline town coordinates

Derived from [GeoNames](https://www.geonames.org/), downloaded 2026-12-23
under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).
To rebuild `places.tsv.gz`, download `cities1000.zip`, `admin1CodesASCII.txt`
and `countryInfo.txt` from the
[GeoNames dump](https://download.geonames.org/export/dump/). Then run this
command from this directory, replacing each file name with the path to your
download.

```sh
go run ./cmd/gen-places cities1000.zip admin1CodesASCII.txt countryInfo.txt > places.tsv.gz
```

GeoNames places Sintra in Portugal, La Aguada in Venezuela and one of its two
Sarupathar entries in India far from the real towns. The command corrects those
three positions.

The compressed, tab-separated file starts with the codes and names of countries,
then of their regions, such as states and provinces. Each town row holds the
town's name, its country and region code, latitude, longitude and population.
If GeoNames spells the name differently in ASCII, a second row holds that
spelling. Towns with more than 100,000 people also list their alternative names
in Latin script.
