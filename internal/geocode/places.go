// Package geocode resolves postal addresses against embedded GeoNames data.
package geocode

import (
	"bufio"
	"cmp"
	"compress/gzip"
	_ "embed"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"go.kenn.io/kit/search/textmatch"
	"golang.org/x/text/language"
)

//go:embed places.tsv.gz
var placeData string

type Place struct {
	Label     string  `json:"label"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

type Address struct {
	Locality, Region, CountryCode, CountryName string
	FreeText, StreetAddress, OriginalValue     string
}

func (a Address) Text() string {
	return cmp.Or(a.StreetAddress, a.FreeText, a.OriginalValue)
}

func fold(s string) string { return strings.Join(strings.Fields(textmatch.Fold(s)), " ") }

type placeNames struct {
	countries, countryNames, regions map[string]string
	qualifiers                       map[string][]string
}

// Cache only the dictionaries preceding the town rows.
var placeDictionary = sync.OnceValues(func() (*placeNames, error) {
	reader, err := gzip.NewReader(strings.NewReader(placeData))
	if err != nil {
		return nil, fmt.Errorf("open place dictionary: %w", err)
	}
	defer func() { _ = reader.Close() }()
	d := &placeNames{
		countries: map[string]string{
			"united states of america": "US", "u.s.": "US", "u.s.a.": "US",
			"netherlands": "NL", "czech republic": "CZ",
			"great britain": "GB", "england": "GB", "scotland": "GB", "wales": "GB",
		},
		countryNames: map[string]string{},
		regions:      map[string]string{},
		qualifiers:   map[string][]string{},
	}
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		fields := strings.Split(scanner.Text(), "\t")
		if len(fields) != 2 {
			break
		}
		if strings.Contains(fields[0], ".") {
			id := fields[0]
			d.regions[id] = fields[1]
			label := fold(fields[1])
			d.qualifiers[label] = append(d.qualifiers[label], id)
			cc, code, _ := strings.Cut(id, ".")
			if cc == "CA" {
				code = canadianProvinces[code]
			}
			if code != "" && !strings.ContainsAny(code, "0123456789") {
				code = fold(code)
				d.qualifiers[code] = append(d.qualifiers[code], id)
			}
		} else {
			d.countries[fold(fields[1])] = fields[0]
			d.countryNames[fields[0]] = fields[1]
		}
	}
	return d, scanner.Err()
})

type placeQualifier struct {
	country string
	allowed []string
}

func (d *placeNames) canonical(region, country string) placeQualifier {
	country = fold(country)
	if code, ok := d.countries[country]; ok {
		country = code
	} else if r, err := language.ParseRegion(country); err == nil {
		country = r.Canonicalize().String()
	}
	region = fold(region)
	var allowed []string
	for _, id := range d.qualifiers[region] {
		if country == "" || strings.HasPrefix(id, country+".") {
			allowed = append(allowed, id)
		} else if allowed == nil && fold(d.regions[id]) == region {
			// A full name binds even outside its country. A foreign
			// abbreviation may stand for an unlisted local region.
			allowed = []string{}
		}
	}
	return placeQualifier{country, allowed}
}

var canadianProvinces = map[string]string{
	"01": "AB", "02": "BC", "03": "MB", "04": "NB", "05": "NL", "07": "NS", "08": "ON", "09": "PE", "10": "QC", "11": "SK", "12": "YT", "13": "NT", "14": "NU",
}

type town struct {
	Place

	regionID      string
	population    int
	largeMainName bool
}

func (q placeQualifier) matches(t town) bool {
	return (q.country == "" || strings.HasPrefix(t.regionID, q.country+".")) && (q.allowed == nil || slices.Contains(q.allowed, t.regionID))
}

// scan visits matching main names and aliases without retaining the town list.
func (d *placeNames) scan(want func(string) bool, visit func(string, town)) error {
	reader, err := gzip.NewReader(strings.NewReader(placeData))
	if err != nil {
		return fmt.Errorf("open town data: %w", err)
	}
	defer func() { _ = reader.Close() }()
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		f := strings.Split(scanner.Text(), "\t")
		if len(f) == 2 {
			continue
		}
		for i, name := range f {
			if i > 0 && i < 5 {
				continue
			}
			key := fold(name)
			if !want(key) {
				continue
			}
			lat, err := strconv.ParseFloat(f[2], 64)
			if err != nil {
				return fmt.Errorf("parse town latitude: %w", err)
			}
			lon, err := strconv.ParseFloat(f[3], 64)
			if err != nil {
				return fmt.Errorf("parse town longitude: %w", err)
			}
			pop, err := strconv.Atoi(f[4])
			if err != nil {
				return fmt.Errorf("parse town population: %w", err)
			}
			cc, _, _ := strings.Cut(f[1], ".")
			labels := []string{f[0], d.regions[f[1]], d.countryNames[cc]}
			labels = slices.DeleteFunc(labels, func(s string) bool { return s == "" })
			visit(key, town{
				Label: strings.Join(labels, ", "), Latitude: lat, Longitude: lon,
				regionID: f[1], population: pop, largeMainName: i == 0 && pop > 100_000,
			})
		}
	}
	return scanner.Err()
}

func parts(text string) []string {
	var parts []string
	for part := range strings.SplitSeq(text, ",") {
		words := slices.DeleteFunc(strings.Fields(part), func(w string) bool { return strings.IndexFunc(w, unicode.IsDigit) >= 0 })
		if len(words) > 0 {
			parts = append(parts, fold(strings.Join(words, " ")))
		}
	}
	return parts
}

// Locate returns one result per address, with an empty label for no match.
func Locate(addresses []Address) ([]Place, error) {
	results := make([]Place, len(addresses))
	if len(addresses) == 0 {
		return results, nil
	}
	d, err := placeDictionary()
	if err != nil {
		return nil, err
	}
	names := make([][]string, len(addresses))
	candidates := map[string][]town{}
	for i, a := range addresses {
		if a.Locality != "" {
			names[i] = []string{fold(a.Locality)}
		} else {
			names[i] = parts(a.Text())
		}
		for _, name := range names[i][max(0, len(names[i])-3):] {
			candidates[name] = nil
		}
	}
	err = d.scan(func(key string) bool {
		_, ok := candidates[key]
		return ok
	}, func(key string, t town) {
		candidates[key] = append(candidates[key], t)
	})
	if err != nil {
		return nil, err
	}
	for i, a := range addresses {
		country := cmp.Or(a.CountryCode, a.CountryName, d.countries[fold(a.Locality)])
		results[i] = d.locate(names[i], d.canonical(a.Region, country), a.Locality != "", candidates)
	}
	return results, nil
}

func (d *placeNames) locate(p []string, address placeQualifier, declared bool, candidates map[string][]town) Place {
	choose := func(name string, q placeQualifier) Place {
		if !declared && address.country == "" && q.country == "" && d.countryNames[d.canonical("", name).country] != "" {
			return Place{}
		}
		var best town
		for _, t := range candidates[name] {
			if !address.matches(t) || !q.matches(t) {
				continue
			}
			if best.Label == "" || t.largeMainName && !best.largeMainName ||
				t.largeMainName == best.largeMainName && t.population > best.population {
				best = t
			}
		}
		return best.Place
	}
	n := len(p)
	if n >= 3 {
		if place := choose(p[n-3], d.canonical(p[n-2], p[n-1])); place.Label != "" {
			return place
		}
	}
	if n >= 2 {
		q := d.canonical(p[n-1], address.country)
		if q.allowed != nil {
			if place := choose(p[n-2], q); place.Label != "" {
				return place
			}
		}
		// A trailing region is not evidence for a namesake town elsewhere.
		region := ""
		if n >= 3 {
			region = p[n-2]
		}
		if place := choose(p[n-2], d.canonical(region, p[n-1])); place.Label != "" {
			return place
		}
		// An unknown suffix after a town may be a region, not another town.
		if q.allowed == nil && len(candidates[p[n-2]]) != 0 {
			return Place{}
		}
	}
	if n == 0 {
		return Place{}
	}
	region := ""
	if n >= 2 {
		region = p[n-1]
	}
	return choose(p[n-1], d.canonical(region, address.country))
}

// Search ranks exact matches before prefixes, then by descending population.
func Search(query string) ([]Place, error) {
	d, err := placeDictionary()
	if err != nil {
		return nil, err
	}
	p := strings.Split(query, ",")
	name := fold(p[0])
	if name == "" || len(p) > 3 {
		return []Place{}, nil
	}
	var q placeQualifier
	var region placeQualifier
	switch len(p) {
	case 2:
		// A single qualifier can name either a region or a country
		// (for example, CA means California or Canada).
		region = d.canonical(p[1], "")
		q = d.canonical("", p[1])
	case 3:
		q = d.canonical(p[1], p[2])
		if q.allowed == nil && fold(p[1]) != "" {
			return []Place{}, nil
		}
	}
	type match struct {
		town

		exact bool
	}
	var top []match
	err = d.scan(func(key string) bool { return strings.HasPrefix(key, name) }, func(key string, t town) {
		if !q.matches(t) && (region.allowed == nil || !region.matches(t)) {
			return
		}
		m := match{t, key == name}
		i := 0
		for ; i < len(top); i++ {
			other := top[i]
			if m.exact && !other.exact || m.exact == other.exact && m.population > other.population {
				break
			}
			if other.Latitude == t.Latitude && other.Longitude == t.Longitude {
				return
			}
		}
		if i >= 5 {
			return
		}
		top = slices.DeleteFunc(top, func(other match) bool { return other.Latitude == t.Latitude && other.Longitude == t.Longitude })
		top = slices.Insert(top, i, m)
		top = top[:min(5, len(top))]
	})
	if err != nil {
		return nil, err
	}
	places := make([]Place, len(top))
	for i, m := range top {
		places[i] = m.Place
	}
	return places, nil
}
