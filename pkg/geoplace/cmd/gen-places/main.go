// Command gen-places rebuilds the files in pkg/geoplace/data:
//
//   - towns.tsv.gz, from GeoNames (https://www.geonames.org, CC BY 4.0): every
//     place with more than 500 people, less the districts of a larger city.
//   - countries.jsonl.gz, from Natural Earth (public domain): country borders.
//
// Run it from the repository root:
//
//	go run ./pkg/geoplace/cmd/gen-places
//
// The output is committed; nothing reads the network at build or test time.
// A new file is loaded into Postgres by the next server to start
// (geoplace.Store.Sync).
package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/FACorreiaa/loci-connect-api/pkg/geo"
)

const (
	geonames     = "https://download.geonames.org/export/dump/"
	naturalEarth = "https://raw.githubusercontent.com/nvkelso/natural-earth-vector/v5.1.2/geojson/ne_10m_admin_0_map_units.geojson"
	outDir       = "pkg/geoplace/data"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	names, err := countryNames(geonames + "countryInfo.txt")
	if err != nil {
		return err
	}
	regions, err := regionNames(geonames + "admin1CodesASCII.txt")
	if err != nil {
		return err
	}
	towns, err := readTowns(geonames + "cities500.zip")
	if err != nil {
		return err
	}
	raw, err := fetch(naturalEarth)
	if err != nil {
		return err
	}
	borders, err := readBorders(raw, names)
	if err != nil {
		return err
	}
	before := len(towns)
	towns = foldDistricts(towns)
	off := markOffBorder(towns, borders)
	if err := writeGzip("towns.tsv.gz", func(w io.Writer) error { return writeTowns(w, towns, regions) }); err != nil {
		return err
	}
	if err := writeGzip("countries.jsonl.gz", func(w io.Writer) error { return writeBorders(w, borders) }); err != nil {
		return err
	}
	log.Printf("%d towns (%d districts folded into their city, %d outside their country's border), %d borders",
		len(towns), before-len(towns), off, len(borders))
	return nil
}

func fetch(url string) ([]byte, error) {
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

// lines calls f with the tab-separated fields of every line that is not a comment.
func lines(r io.Reader, f func([]string) error) error {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for s.Scan() {
		if strings.HasPrefix(s.Text(), "#") || s.Text() == "" {
			continue
		}
		if err := f(strings.Split(s.Text(), "\t")); err != nil {
			return err
		}
	}
	return s.Err()
}

// countryNames maps an ISO code to GeoNames' English country name.
func countryNames(url string) (map[string]string, error) {
	b, err := fetch(url)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	err = lines(bytes.NewReader(b), func(x []string) error {
		if len(x) < 5 {
			return fmt.Errorf("countryInfo: short line %q", x)
		}
		out[x[0]] = x[4]
		return nil
	})
	return out, err
}

// regionNames maps "PT.14" to "Lisbon".
func regionNames(url string) (map[string]string, error) {
	b, err := fetch(url)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	err = lines(bytes.NewReader(b), func(x []string) error {
		if len(x) < 2 {
			return fmt.Errorf("admin1: short line %q", x)
		}
		out[x[0]] = x[1]
		return nil
	})
	return out, err
}

type town struct {
	id         int64
	name       string
	lat, lon   float64
	feature    string
	country    string
	admin      [4]string
	population int
	// offBorder is set when the town lies outside its own country as the
	// borders draw it.
	offBorder bool
}

// corrections fixes positions GeoNames has wrong. Report them there too, and
// drop the entry once the dump is right.
var corrections = map[string][2]float64{
	// Listed 36 km south of the town, in the sea off Cape Espichel.
	"PT/Sintra/PPLA2": {38.7975, -9.3904},
}

func readTowns(url string) ([]town, error) {
	b, err := fetch(url)
	if err != nil {
		return nil, err
	}
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, err
	}
	f, err := zr.Open("cities500.txt")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	corrected := 0
	var out []town
	err = lines(f, func(x []string) error {
		if len(x) < 18 {
			return fmt.Errorf("cities500: short line %q", x)
		}
		switch x[7] {
		// Sections of a town, farms, and places that are gone.
		case "PPLX", "PPLF", "PPLH", "PPLQ", "PPLW", "PPLCH":
			return nil
		}
		t := town{name: x[1], feature: x[7], country: x[8], admin: [4]string{x[10], x[11], x[12], x[13]}}
		var err1, err2, err3, err4 error
		t.id, err1 = strconv.ParseInt(x[0], 10, 64)
		t.lat, err2 = strconv.ParseFloat(x[4], 64)
		t.lon, err3 = strconv.ParseFloat(x[5], 64)
		t.population, err4 = strconv.Atoi(x[14])
		if err := errors.Join(err1, err2, err3, err4); err != nil {
			return fmt.Errorf("cities500: %q: %w", x[1], err)
		}
		if p, ok := corrections[t.country+"/"+t.name+"/"+t.feature]; ok {
			t.lat, t.lon = p[0], p[1]
			corrected++
		}
		out = append(out, t)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if corrected != len(corrections) {
		return nil, fmt.Errorf("%d of %d corrections matched a town", corrected, len(corrections))
	}
	return out, nil
}

// reachKm is roughly how far a town extends: the radius of a circle holding
// its people at 4,000 per km². It is what lets a point 6 km from the middle of
// Lisbon be in Lisbon, while 6 km from a village is somewhere else.
func reachKm(t town) float64 {
	least := 0.5
	switch t.feature {
	case "PPLC", "PPLA", "PPLA2":
		// A seat of government; many have no population on record.
		least = 1
	}
	return min(30, max(least, math.Sqrt(float64(t.population)/(math.Pi*4000))))
}

// foldDistricts drops the places that are part of a larger city: GeoNames
// lists Baixa and Paris's 18th arrondissement as towns of their own. A place
// is part of a city that is near, at least three times its size and in the
// same administrative areas, as far as both name them. The last rule is what
// keeps L'Hospitalet apart from Barcelona and Almada apart from Lisbon.
func foldDistricts(towns []town) []town {
	type cell struct{ lat, lon int }
	at := func(t town) cell { return cell{int(math.Floor(t.lat)), int(math.Floor(t.lon))} }
	grid := map[cell][]int{}
	for i, t := range towns {
		grid[at(t)] = append(grid[at(t)], i)
	}
	folded := make([]bool, len(towns))
	for _, city := range towns {
		if city.population < 100_000 {
			continue
		}
		c := at(city)
		for dlat := -1; dlat <= 1; dlat++ {
			for dlon := -1; dlon <= 1; dlon++ {
				for _, i := range grid[cell{c.lat + dlat, c.lon + dlon}] {
					if partOf(towns[i], city) {
						folded[i] = true
					}
				}
			}
		}
	}
	out := make([]town, 0, len(towns))
	for i, t := range towns {
		if !folded[i] {
			out = append(out, t)
		}
	}
	return out
}

func partOf(t, city town) bool {
	if t.id == city.id || t.country != city.country || t.admin[0] != city.admin[0] ||
		t.population*3 > city.population || t.feature == "PPLC" || t.feature == "PPLA" {
		return false
	}
	for i := 1; i < len(t.admin); i++ {
		if t.admin[i] != "" && city.admin[i] != "" && t.admin[i] != city.admin[i] {
			return false
		}
	}
	return geo.HaversineKm(t.lat, t.lon, city.lat, city.lon) <= 1.5*reachKm(city)
}

func writeTowns(w io.Writer, towns []town, regions map[string]string) error {
	sort.Slice(towns, func(i, j int) bool { return towns[i].id < towns[j].id })
	for _, t := range towns {
		if _, err := fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%.4f\t%.4f\t%.2f\t%t\n",
			t.id, t.name, t.country, regions[t.country+"."+t.admin[0]], t.lat, t.lon, reachKm(t), t.offBorder); err != nil {
			return err
		}
	}
	return nil
}

// unlisted gives a country to the areas Natural Earth draws without an ISO
// code, by the country whose holidays and advisories apply there. Areas in
// neither map (reefs, buffer zones, disputed ice) are left without one.
var unlisted = map[string]string{
	"Northern Cyprus":              "CY",
	"Cyprus No Mans Area":          "CY",
	"Akrotiri Sovereign Base Area": "CY",
	"Dhekelia Sovereign Base Area": "CY",
	"Somaliland":                   "SO",
	"US Naval Base Guantanamo Bay": "CU",
}

type border struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Area area   `json:"area"`
}

// area is a GeoJSON MultiPolygon.
type area struct {
	Type        string           `json:"type"`
	Coordinates [][][][2]float64 `json:"coordinates"`
}

func readBorders(raw []byte, names map[string]string) ([]border, error) {
	var in struct {
		Features []struct {
			Properties struct {
				Code string `json:"ISO_A2_EH"`
				Unit string `json:"GEOUNIT"`
			} `json:"properties"`
			Geometry struct {
				Type        string          `json:"type"`
				Coordinates json.RawMessage `json:"coordinates"`
			} `json:"geometry"`
		} `json:"features"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	var out []border
	for _, f := range in.Features {
		code := f.Properties.Code
		if names[code] == "" {
			code = unlisted[f.Properties.Unit]
		}
		if code == "" {
			log.Printf("no country for %q (%s)", f.Properties.Unit, f.Properties.Code)
			continue
		}
		polygons := make([][][][2]float64, 1)
		var err error
		if f.Geometry.Type == "Polygon" {
			err = json.Unmarshal(f.Geometry.Coordinates, &polygons[0])
		} else {
			err = json.Unmarshal(f.Geometry.Coordinates, &polygons)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.Properties.Unit, err)
		}
		// Four decimals is about 10 m: far finer than the borders themselves,
		// and a third of the file.
		for _, rings := range polygons {
			for _, ring := range rings {
				for i, p := range ring {
					ring[i] = [2]float64{math.Round(p[0]*1e4) / 1e4, math.Round(p[1]*1e4) / 1e4}
				}
			}
		}
		out = append(out, border{Code: code, Name: names[code], Area: area{Type: "MultiPolygon", Coordinates: polygons}})
	}
	return out, nil
}

func writeBorders(w io.Writer, borders []border) error {
	enc := json.NewEncoder(w)
	for _, b := range borders {
		if err := enc.Encode(b); err != nil {
			return err
		}
	}
	return nil
}

// markOffBorder marks the towns that lie outside their own country as drawn,
// and counts them. The borders are coarse, so they cut through or past towns
// that stand on them: Konstanz is drawn in Switzerland and Irun in France. The
// lookup trusts such a town over the border.
func markOffBorder(towns []town, borders []border) int {
	type ring struct {
		points                 [][2]float64
		minLat, maxLat, maxLon float64
	}
	rings := map[string][]ring{}
	for _, b := range borders {
		for _, polygon := range b.Area.Coordinates {
			for _, points := range polygon {
				r := ring{points: points, minLat: 90, maxLat: -90, maxLon: -180}
				for _, p := range points {
					r.minLat, r.maxLat, r.maxLon = min(r.minLat, p[1]), max(r.maxLat, p[1]), max(r.maxLon, p[0])
				}
				rings[b.Code] = append(rings[b.Code], r)
			}
		}
	}
	n := 0
	for i := range towns {
		t := &towns[i]
		// A point is inside when a line east from it crosses the edges an odd
		// number of times.
		inside := false
		for _, r := range rings[t.country] {
			if t.lat < r.minLat || t.lat > r.maxLat || t.lon > r.maxLon {
				continue
			}
			for k := 1; k < len(r.points); k++ {
				a, b := r.points[k-1], r.points[k]
				if (a[1] > t.lat) != (b[1] > t.lat) && t.lon < (b[0]-a[0])*(t.lat-a[1])/(b[1]-a[1])+a[0] {
					inside = !inside
				}
			}
		}
		if !inside {
			t.offBorder = true
			n++
		}
	}
	return n
}

func writeGzip(name string, write func(io.Writer) error) error {
	var buf bytes.Buffer
	// No name or time in the header, so the same data gives the same bytes.
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return err
	}
	if err := write(zw); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	log.Printf("%s: %.1f MB", name, float64(buf.Len())/1e6)
	return os.WriteFile(filepath.Join(outDir, name), buf.Bytes(), 0o644) //nolint:gosec // committed data, not a secret
}
