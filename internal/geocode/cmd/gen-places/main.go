// Command gen-places trims the GeoNames dump for offline Directory searches.
package main

import (
	"archive/zip"
	"bufio"
	"compress/gzip"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"
	"unicode"
)

func main() {
	if len(os.Args) != 4 {
		log.Fatal("usage: gen-places cities1000.zip admin1CodesASCII.txt countryInfo.txt > places.tsv.gz")
	}
	out, err := gzip.NewWriterLevel(os.Stdout, gzip.BestCompression)
	check(err)
	// Prefix the towns with country and region dictionaries so even a
	// qualifier with no matching town can be recognized.
	for _, path := range []string{os.Args[3], os.Args[2]} {
		f, err := os.Open(path) // #nosec G703 -- This offline generator reads the input files explicitly named by the operator.
		check(err)
		rows(f, func(fields []string) {
			name := fields[1]
			if !strings.Contains(fields[0], ".") {
				name = fields[4]
			}
			_, err := fmt.Fprintln(out, fields[0]+"\t"+name)
			check(err)
		})
		check(f.Close())
	}
	archive, err := zip.OpenReader(os.Args[1])
	check(err)
	cities, err := archive.Open("cities1000.txt")
	check(err)
	// GeoNames misplaces these towns. Key corrections by GeoNames ID.
	corrections := map[string]struct{ lat, lon string }{
		"2262912": {"38.79848", "-9.38809"},  // Sintra
		"3785489": {"11.27667", "-69.46444"}, // La Aguada
		"7302858": {"26.19264", "93.86413"},  // Sarupathar
	}
	rows(cities, func(f []string) {
		pop, err := strconv.Atoi(f[14])
		check(err)
		if pos, ok := corrections[f[0]]; ok {
			f[4], f[5] = pos.lat, pos.lon
		}
		row := []string{f[1], f[8] + "." + f[10], f[4], f[5], f[14]}
		if pop > 100000 {
			for alias := range strings.SplitSeq(f[3], ",") {
				if alias != "" && alias != f[1] && strings.IndexFunc(alias, nonLatin) < 0 {
					row = append(row, alias)
				}
			}
		}
		_, err = fmt.Fprintln(out, strings.Join(row, "\t"))
		check(err)
		if f[2] != "" && f[2] != f[1] {
			row[0] = f[2]
			_, err = fmt.Fprintln(out, strings.Join(row[:5], "\t"))
			check(err)
		}
	})
	check(cities.Close())
	check(archive.Close())
	check(out.Close())
}

func nonLatin(r rune) bool { return unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) }

func rows(r io.Reader, emit func([]string)) {
	s := bufio.NewScanner(r)
	for s.Scan() {
		line := s.Text()
		if line != "" && !strings.HasPrefix(line, "#") {
			emit(strings.Split(line, "\t"))
		}
	}
	check(s.Err())
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
