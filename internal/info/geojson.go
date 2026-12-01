package info

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/geojson"
)

// sampleFeatures is how many features are read without --all.
const sampleFeatures = 1000

type geoStats struct {
	top      string
	name     string
	crs      string
	features int
	sampled  bool
	geoms    map[string]int
	props    map[string]int
	bound    orb.Bound
	hasBound bool
}

func (s *geoStats) add(g orb.Geometry, props map[string]any) {
	s.features++
	if g == nil {
		s.geoms["none (null geometry)"]++
	} else {
		s.geoms[g.GeoJSONType()]++
		b := g.Bound()
		if !b.IsEmpty() {
			if s.hasBound {
				s.bound = s.bound.Union(b)
			} else {
				s.bound, s.hasBound = b, true
			}
		}
	}
	for k := range props {
		s.props[k]++
	}
}

func geojsonInfo(r *report, path string, all bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	s, err := readGeoJSON(bufio.NewReaderSize(f, 1<<20), all)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	r.kv("Type", "GeoJSON %s", s.top)
	if s.name != "" {
		r.kv("Name", "%s", s.name)
	}
	if s.crs != "" {
		r.kv("CRS", "%s", s.crs)
	}
	count := commas(int64(s.features))
	if s.sampled {
		count = "at least " + count + " (only the first " + commas(sampleFeatures) + " were read; use --all for the rest)"
	}
	r.kv("Features", "%s", count)
	if s.hasBound {
		r.kv("Bounds", "%s", bounds([4]float64{s.bound.Min[0], s.bound.Min[1], s.bound.Max[0], s.bound.Max[1]}))
	}
	if len(s.geoms) > 0 {
		r.section("Geometry types")
		for _, k := range sortedByCount(s.geoms) {
			r.line("%-22s %s", k, commas(int64(s.geoms[k])))
		}
	}
	if len(s.props) > 0 {
		r.section("Properties")
		keys := sortedByCount(s.props)
		for i, k := range keys {
			if i == 25 {
				r.line("... %d more", len(keys)-25)
				break
			}
			r.line("%-22s in %s features", k, commas(int64(s.props[k])))
		}
	}
	return nil
}

func sortedByCount(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if m[keys[i]] != m[keys[j]] {
			return m[keys[i]] > m[keys[j]]
		}
		return keys[i] < keys[j]
	})
	return keys
}

// readGeoJSON walks the top-level object, decoding features one at a time so a
// large file does not need to fit in memory.
func readGeoJSON(src io.Reader, all bool) (*geoStats, error) {
	s := &geoStats{geoms: map[string]int{}, props: map[string]int{}}
	dec := json.NewDecoder(src)
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, fmt.Errorf("not a JSON object")
	}
	var coords json.RawMessage
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := tok.(string)
		switch key {
		case "type":
			if err := dec.Decode(&s.top); err != nil {
				return nil, err
			}
		case "name":
			var name string
			if dec.Decode(&name) != nil {
				name = ""
			}
			s.name = name
		case "crs":
			var crs struct {
				Properties struct {
					Name string `json:"name"`
				} `json:"properties"`
			}
			if err := dec.Decode(&crs); err != nil {
				return nil, err
			}
			s.crs = crs.Properties.Name
		case "features":
			if t, err := dec.Token(); err != nil || t != json.Delim('[') {
				return nil, fmt.Errorf("features is not an array")
			}
			for dec.More() {
				if !all && s.features >= sampleFeatures {
					s.sampled = true
					if s.top == "" {
						s.top = "FeatureCollection"
					}
					return s, nil
				}
				var ft geojson.Feature
				if err := dec.Decode(&ft); err != nil {
					return nil, fmt.Errorf("feature %d: %w", s.features+1, err)
				}
				s.add(ft.Geometry, ft.Properties)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
		case "geometry": // the file is a single Feature
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return nil, err
			}
			g, err := geojson.UnmarshalGeometry(raw)
			if err != nil {
				return nil, err
			}
			s.add(g.Geometry(), nil)
		case "coordinates": // the file is a single geometry
			if err := dec.Decode(&coords); err != nil {
				return nil, err
			}
		default:
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, err
			}
		}
	}
	if coords != nil {
		raw, _ := json.Marshal(map[string]any{"type": s.top, "coordinates": coords})
		g, err := geojson.UnmarshalGeometry(raw)
		if err != nil {
			return nil, err
		}
		s.add(g.Geometry(), nil)
		s.features = 1
	}
	return s, nil
}
