// Package geocode resolves postal addresses against embedded GeoNames data.
package geocode

import (
	"bufio"
	"cmp"
	"compress/gzip"
	_ "embed"
	"fmt"
	"math"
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

// DistanceKM returns the great-circle distance using the haversine formula.
func (p Place) DistanceKM(latitude, longitude float64) float64 {
	const rad = math.Pi / 180
	const earthRadiusKM = 6371
	x := math.Sin((latitude - p.Latitude) * rad / 2)
	y := math.Sin((longitude - p.Longitude) * rad / 2)
	a := x*x + math.Cos(p.Latitude*rad)*math.Cos(latitude*rad)*y*y
	return 2 * earthRadiusKM * math.Asin(min(1, math.Sqrt(a)))
}

type Address struct {
	Locality, Region, CountryCode, CountryName string
	FreeText, StreetAddress, OriginalValue     string
}

func (a Address) Text() string {
	return cmp.Or(a.StreetAddress, a.FreeText, a.OriginalValue)
}

func fold(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(textmatch.Fold(s), ".", "")), " ")
}

// AddressNamesTown reports whether address contains town as a sequence of whole words.
func AddressNamesTown(address, town string) bool {
	words := func(s string) string {
		return strings.Join(strings.FieldsFunc(textmatch.Fold(s), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
		}), " ")
	}
	name := words(town)
	return name != "" && strings.Contains(" "+words(address)+" ", " "+name+" ")
}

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
			"united states of america": "US", "usa": "US", "us": "US",
			"netherlands": "NL", "czech republic": "CZ", "great britain": "GB", "uk": "GB",
			"uae": "AE", "korea": "KR", "turkiye": "TR", "viet nam": "VN",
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
			switch cc {
			case "AU":
				code = australianStates[code]
			case "CA":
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
	region, country = fold(region), fold(country)
	var allowed []string
	if code, ok := d.countries[country]; ok {
		country = code
	} else if r, err := language.ParseRegion(country); err == nil {
		country = r.Canonicalize().String()
	} else if ids := d.qualifiers[country]; len(ids) > 0 {
		if regions := d.qualifiers[region]; len(regions) != 0 {
			ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !slices.Contains(regions, id) })
		}
		return placeQualifier{allowed: ids}
	}
	for _, id := range d.qualifiers[region] {
		if country == "" || strings.HasPrefix(id, country+".") {
			allowed = append(allowed, id)
		}
	}
	// A full name abroad or an unread region alone binds to nothing; an abbreviation abroad may be local.
	if allowed == nil && region != "" && (country == "" || d.fullRegion(region, d.qualifiers[region])) {
		allowed = []string{}
	}
	return placeQualifier{country, allowed}
}

var australianStates = map[string]string{
	"01": "ACT", "02": "NSW", "03": "NT", "04": "QLD", "05": "SA", "06": "TAS", "07": "VIC", "08": "WA",
}

var canadianProvinces = map[string]string{
	"01": "AB", "02": "BC", "03": "MB", "04": "NB", "05": "NL", "07": "NS", "08": "ON", "09": "PE", "10": "QC", "11": "SK", "12": "YT", "13": "NT", "14": "NU",
}

type town struct {
	Place

	regionID   string
	population int
	mainName   bool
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
				regionID: f[1], population: pop, mainName: i == 0,
			})
		}
	}
	return scanner.Err()
}

type addressPart struct {
	name     string
	numbered bool
}

func parts(text string) []addressPart {
	var parts []addressPart
	for part := range strings.FieldsFuncSeq(text, func(r rune) bool { return strings.ContainsRune(",;\r\n", r) }) {
		fields := strings.Fields(part)
		words := slices.DeleteFunc(fields, func(w string) bool { return strings.IndexFunc(w, unicode.IsDigit) >= 0 })
		if len(words) > 0 {
			parts = append(parts, addressPart{fold(strings.Join(words, " ")), len(words) != len(fields)})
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
	names := make([][]addressPart, len(addresses))
	candidates := map[string][]town{}
	for i, a := range addresses {
		if a.Locality != "" {
			names[i] = []addressPart{{name: fold(a.Locality)}}
		} else {
			names[i] = parts(a.Text())
		}
		for _, part := range names[i][max(0, len(names[i])-4):] {
			candidates[part.name] = nil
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
		results[i] = d.resolve(a, names[i], candidates)
	}
	return results, nil
}

// resolve applies an address's region and country fields to its town or typed line.
func (d *placeNames) resolve(a Address, p []addressPart, candidates map[string][]town) Place {
	country := cmp.Or(a.CountryCode, a.CountryName)
	if country == "" && a.Region == "" {
		country = d.countries[fold(a.Locality)]
	}
	q := d.canonical(a.Region, country)
	place := d.locate(p, q, a.Locality != "", candidates)
	// A typed line that finds nothing may have its country or region in a field.
	end := fold(cmp.Or(a.CountryCode, a.CountryName, a.Region))
	if place.Label == "" && a.Locality == "" && end != "" && len(p) > 1 {
		place = d.locate(append(p, addressPart{name: end}), q, false, candidates)
	}
	return place
}

// foreignRegion reports a town followed by a peer region outside ids, as in
// Toronto, Ontario, CA, where the code after them is a country.
func (d *placeNames) foreignRegion(p []addressPart, end string, ids []string) bool {
	regions := d.qualifiers[p[len(p)-1].name]
	return len(p) > 1 && !p[len(p)-2].numbered && slices.ContainsFunc(regions, d.peer(end, ids)) &&
		!slices.ContainsFunc(regions, func(id string) bool { return slices.Contains(ids, id) })
}

// peer matches regions of the country end names, or of a country with a state in ids.
func (d *placeNames) peer(end string, ids []string) func(string) bool {
	named := d.canonical("", end).country
	return func(id string) bool {
		country, _, _ := strings.Cut(id, ".")
		return country == named || slices.ContainsFunc(ids, func(s string) bool { return strings.HasPrefix(s, country+".") })
	}
}

func (d *placeNames) fullRegion(name string, ids []string) bool {
	for _, id := range ids {
		if fold(d.regions[id]) == name {
			return true
		}
	}
	return false
}

func (d *placeNames) locate(p []addressPart, address placeQualifier, declared bool, candidates map[string][]town) Place {
	choose := func(name string, q placeQualifier) Place {
		var best, alias town
		for _, t := range candidates[name] {
			if !address.matches(t) || !q.matches(t) {
				continue
			}
			if t.mainName {
				if best.Label == "" || t.population > best.population {
					best = t
				}
			} else if alias.Label == "" || t.population > alias.population {
				alias = t
			}
		}
		// A country in the town field must not match a town's other name.
		if best.Label == "" && (!declared || d.countries[name] == "") {
			return alias.Place
		}
		if declared && address.country == "" && address.allowed == nil && best.population <= 100_000 && alias.population > best.population {
			return Place{}
		}
		return best.Place
	}
	if declared {
		return choose(p[0].name, placeQualifier{})
	}
	if len(p) < 2 {
		return Place{}
	}

	find := func(parts []addressPart, q placeQualifier) Place {
		n := len(parts)
		name := parts[n-1].name
		town := choose(name, q)
		if n < 2 || parts[n-2].numbered || d.fullRegion(name, d.qualifiers[name]) {
			return town
		}
		return unambiguous(town, choose(parts[n-2].name, q))
	}

	// CA can mean California or Canada. Prefer a town in the region.
	end, p := p[len(p)-1].name, p[:len(p)-1]
	if ids := d.qualifiers[end]; len(ids) != 0 && !d.foreignRegion(p, end, ids) {
		if town := find(p, placeQualifier{allowed: ids}); town.Label != "" {
			return town
		}
	}
	country := d.canonical("", end).country
	if d.countryNames[country] == "" {
		return Place{}
	}
	region := p[len(p)-1].name
	q := d.canonical(region, country)
	if len(q.allowed) == 0 {
		return find(p, placeQualifier{country: country})
	}
	p = p[:len(p)-1]
	// A numbered street can precede a city named for its region.
	if d.fullRegion(region, q.allowed) && (len(p) == 0 || p[len(p)-1].numbered) {
		city := cmp.Or(choose(region, q), choose(region, d.ownDistrict(region, country, candidates[region])))
		if len(p) == 0 {
			return city
		}
		if city.Label != "" {
			return unambiguous(city, choose(p[len(p)-1].name, q))
		}
	}
	if len(p) == 0 {
		return Place{}
	}
	return find(p, q)
}

// ownDistrict allows the regions of country named after a large city in them,
// where a capital such as Buenos Aires or Sofia can be filed.
func (d *placeNames) ownDistrict(name, country string, towns []town) placeQualifier {
	ids := []string{} // not nil, which would allow every region
	for _, t := range towns {
		if t.mainName && t.population > 100_000 && strings.HasPrefix(t.regionID, country+".") &&
			strings.HasPrefix(fold(d.regions[t.regionID]), name) {
			ids = append(ids, t.regionID)
		}
	}
	return placeQualifier{allowed: ids}
}

func unambiguous(a, b Place) Place {
	if a.Label == "" {
		return b
	}
	if b.Label != "" && a != b {
		return Place{}
	}
	return a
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
