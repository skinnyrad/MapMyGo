package scan

import (
	"path/filepath"
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/geojson"

	"mapmygo/internal/mbtiles"
)

func tileWith(t *testing.T, feats map[string][]geojson.Properties) []byte {
	t.Helper()
	layers := map[string]*geojson.FeatureCollection{}
	for name, props := range feats {
		fc := &geojson.FeatureCollection{}
		for _, p := range props {
			f := geojson.NewFeature(orb.Point{10, 10})
			f.Properties = p
			fc.Features = append(fc.Features, f)
		}
		layers[name] = fc
	}
	data, err := mvt.Marshal(mvt.NewLayers(layers))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRunFindsLayersFieldsAndValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.mbtiles")
	db, err := mbtiles.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var tiles []mbtiles.Tile
	for i := 0; i < 20; i++ {
		tiles = append(tiles, mbtiles.Tile{Z: 3, X: i % 8, Y: i / 8, Data: tileWith(t, map[string][]geojson.Properties{
			"transportation": {
				{"class": "track", "oneway": 1.0},
				{"class": "motorway", "oneway": 0.0},
				{"class": "track", "oneway": 1.0},
			},
		})})
	}
	tiles = append(tiles, mbtiles.Tile{Z: 6, X: 1, Y: 1, Data: tileWith(t, map[string][]geojson.Properties{
		"water": {{"class": "lake"}},
	})})
	if err := db.Put(tiles); err != nil {
		t.Fatal(err)
	}

	s, err := Run(db, Options{Workers: 4, BatchSize: 7})
	if err != nil {
		t.Fatal(err)
	}

	if len(s.Zooms) != 2 || s.Zooms[0] != 3 || s.Zooms[1] != 6 {
		t.Fatalf("zooms = %v, want [3 6]", s.Zooms)
	}
	tr, ok := s.Layer("transportation")
	if !ok {
		t.Fatal("transportation layer not found")
	}
	if tr.Features != 60 {
		t.Errorf("features = %d, want 60", tr.Features)
	}
	var class Field
	for _, f := range tr.Fields {
		if f.Name == "class" {
			class = f
		}
	}
	if class.TooMany || len(class.Values) != 2 {
		t.Fatalf("class field = %+v", class)
	}
	if class.Values[0].Display != "track" || class.Values[0].Count != 40 {
		t.Errorf("most frequent class = %+v, want track x40", class.Values[0])
	}
	if _, ok := s.Layer("water"); !ok {
		t.Error("water layer not found")
	}
}

func TestManyDistinctValuesAreMarked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "many.mbtiles")
	db, err := mbtiles.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var props []geojson.Properties
	for i := 0; i < MaxValues+5; i++ {
		props = append(props, geojson.Properties{"name": string(rune('a'+i%26)) + string(rune('A'+i/26))})
	}
	if err := db.Put([]mbtiles.Tile{{Z: 0, X: 0, Y: 0, Data: tileWith(t, map[string][]geojson.Properties{"place": props})}}); err != nil {
		t.Fatal(err)
	}

	s, err := Run(db, Options{Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	l, _ := s.Layer("place")
	if len(l.Fields) != 1 || !l.Fields[0].TooMany || len(l.Fields[0].Values) != 0 {
		t.Fatalf("name field = %+v, want TooMany with no values", l.Fields)
	}
}
