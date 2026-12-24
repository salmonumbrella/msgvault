package calevent

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	ical "github.com/emersion/go-ical"
)

// icsEventZones names the zones an event's properties reference.
func icsEventZones(event *ical.Component) map[string]bool {
	used := make(map[string]bool)
	for _, values := range event.Props {
		for _, prop := range values {
			used[normalizeICSZone(prop.Params.Get("TZID"))] = true
		}
	}
	return used
}

const (
	hour       = `([01]\d|2[0-3])`
	zoneOffset = `<[+-]` + hour + `[0-5]\d>[+-]` + hour + `:[0-5]\d`
	transition = `,M([1-9]|1[0-2])\.[1-5]\.[0-6]/` + hour + `:[0-5]\d:[0-5]\d`
)

var customZonePattern = regexp.MustCompile("^" + zoneOffset + "(" + zoneOffset + transition + transition + ")?$")

func icsZoneID(comp *ical.Component) string {
	id, _ := propText(comp.Props, "TZID") // A name that can't be decoded reads as "".
	return normalizeICSZone(id)
}

func icsFileZones(components []*ical.Component) map[string]string {
	zones := make(map[string]string)
	for _, comp := range components {
		id := icsZoneID(comp)
		if _, err := time.LoadLocation(id); err == nil {
			continue
		}
		name := icsZoneName(comp.Children)
		if prior, ok := zones[id]; len(comp.Props["TZID"]) != 1 || ok && prior != name {
			name = ""
		}
		zones[id] = name
	}
	return zones
}

// POSIX offsets count west of UTC, the opposite of TZOFFSETTO.
func icsZoneOffset(p ical.Props, key string) string {
	if len(p[key]) != 1 {
		return ""
	}
	offset := p.Get(key).Value
	if _, err := time.Parse("-0700", offset); err != nil || offset[1:3] > "23" || offset[3:] > "59" {
		return ""
	}
	sign := "-"
	if offset[0] == '-' {
		sign = "+"
	}
	return "<" + offset + ">" + sign + offset[1:3] + ":" + offset[3:]
}

func icsZoneName(parts []*ical.Component) string {
	var offsets []string
	rules := make(map[string]ical.Props)
	for _, part := range parts {
		from, to := icsZoneOffset(part.Props, "TZOFFSETFROM"), icsZoneOffset(part.Props, "TZOFFSETTO")
		if (part.Name != "STANDARD" && part.Name != "DAYLIGHT") || from == "" || to == "" || len(part.Props["DTSTART"]) != 1 {
			return ""
		}
		offsets = append(offsets, from, to)
		rules[part.Name] = part.Props
	}
	if len(slices.Compact(slices.Clone(offsets))) == 1 {
		return offsets[0]
	}
	if len(parts) != 2 || len(rules) != 2 || offsets[0] != offsets[3] || offsets[1] != offsets[2] {
		return ""
	}
	standard, daylight := rules["STANDARD"], rules["DAYLIGHT"]
	start, end := icsTransition(daylight), icsTransition(standard)
	if start == "" || end == "" {
		return ""
	}
	return icsZoneOffset(standard, "TZOFFSETTO") + icsZoneOffset(daylight, "TZOFFSETTO") + start + end
}

func icsTransition(p ical.Props) string {
	if len(p["RRULE"]) != 1 || p.Get("RDATE") != nil || p.Get("EXDATE") != nil || p.Get("EXRULE") != nil {
		return ""
	}
	wall, err := time.Parse("20060102T150405", p.Get("DTSTART").Value)
	if err != nil || len(p.Get("DTSTART").Value) != len("20060102T150405") || wall.Year() != 1601 {
		return ""
	}
	seen := make(map[string]bool)
	for part := range strings.SplitSeq(p.Get("RRULE").Value, ";") {
		key, _, _ := strings.Cut(part, "=")
		if seen[key] || (part != "FREQ=YEARLY" && part != "INTERVAL=1" && key != "BYMONTH" && key != "BYDAY" && key != "WKST") {
			return ""
		}
		seen[key] = true
	}
	r, err := p.RecurrenceRule()
	if err != nil || len(r.Bymonth) != 1 || len(r.Byweekday) != 1 || r.Bymonth[0] < 2 || r.Bymonth[0] > 11 {
		return ""
	}
	day := r.Byweekday[0]
	week := day.N()
	if week == -1 {
		week = 5
	} else if week < 1 || week > 4 {
		return ""
	}
	return fmt.Sprintf(",M%d.%d.%d/%s", r.Bymonth[0], week, (day.Day()+1)%7, wall.Format("15:04:05"))
}

// LoadZone reloads named zones and stored POSIX rules from ICS calendars.
func LoadZone(name string) (*time.Location, error) {
	if name == "Local" {
		return nil, fmt.Errorf("load time zone %q: host-dependent", name)
	}
	loc, err := time.LoadLocation(name)
	if err != nil && customZonePattern.MatchString(name) {
		// Two TZif v2 blocks with no transitions apply the POSIX footer to all times.
		data := []byte("TZif2" + strings.Repeat("\x00", 46))
		data[39], data[43] = 1, 1
		data = append(data, data...)
		loc, err = time.LoadLocationFromTZData(name, append(data, "\n"+name+"\n"...))
	}
	if err != nil {
		return nil, fmt.Errorf("load time zone %q: %w", name, err)
	}
	return loc, nil
}
