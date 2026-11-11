package edit

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/geojson"

	"mapmygo/internal/config"
	"mapmygo/internal/mbtiles"
	"mapmygo/internal/source"
)

func roadTile(t *testing.T, classes ...string) []byte {
	t.Helper()
	var feats []*geojson.Feature
	for i, c := range classes {
		f := geojson.NewFeature(orb.LineString{{float64(100 * i), 100}, {float64(100*i + 50), 200}})
		f.Properties = geojson.Properties{"class": c}
		feats = append(feats, f)
	}
	layers := mvt.NewLayers(map[string]*geojson.FeatureCollection{
		"transportation": {Features: feats},
		"water":          {Features: []*geojson.Feature{geojson.NewFeature(orb.Point{10, 10})}},
	})
	for _, l := range layers {
		if l.Name == "water" {
			l.Features[0].Properties = geojson.Properties{"class": "lake"}
		}
	}
	raw, err := mvt.Marshal(layers)
	if err != nil {
		t.Fatal(err)
	}
	data, err := gzipBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func newDB(t *testing.T, tiles []mbtiles.Tile) *mbtiles.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "t.mbtiles")
	db, err := mbtiles.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.SetMetadata(map[string]string{"format": "pbf", "name": "t"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Put(tiles); err != nil {
		t.Fatal(err)
	}
	return db
}

func countFeatures(t *testing.T, db *mbtiles.DB, z, x, y int, layer, class string) int {
	t.Helper()
	data, ok, err := db.Get(z, x, y)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return -1
	}
	raw, err := source.Decompress(data, source.EncodingGzip)
	if err != nil {
		t.Fatal(err)
	}
	layers, err := mvt.Unmarshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range layers {
		if l.Name != layer {
			continue
		}
		for _, f := range l.Features {
			if f.Properties["class"] == class {
				n++
			}
		}
	}
	return n
}

func TestRemoveByClassAndZoom(t *testing.T) {
	db := newDB(t, []mbtiles.Tile{
		{Z: 5, X: 1, Y: 1, Data: roadTile(t, "track", "motorway", "track")},
		{Z: 12, X: 4, Y: 4, Data: roadTile(t, "track", "motorway")},
	})

	rules, err := CompileRules([]config.Rule{{
		Layer:  "transportation",
		Where:  []any{"==", "class", "track"},
		Zoom:   []int{0, 10},
		Action: "remove",
	}})
	if err != nil {
		t.Fatal(err)
	}
	st, err := Remove(db, rules, Options{Workers: 2, BatchSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	if st.Changed != 1 || st.FeaturesRemoved != 2 {
		t.Fatalf("stats = %+v", st)
	}
	if n := countFeatures(t, db, 5, 1, 1, "transportation", "track"); n != 0 {
		t.Errorf("tracks at z5 = %d, want 0", n)
	}
	if n := countFeatures(t, db, 5, 1, 1, "transportation", "motorway"); n != 1 {
		t.Errorf("motorways at z5 = %d, want 1", n)
	}
	if n := countFeatures(t, db, 12, 4, 4, "transportation", "track"); n != 1 {
		t.Errorf("tracks at z12 = %d, want 1 (outside zoom range)", n)
	}
}

func TestRemoveWholeLayerDeletesEmptyTiles(t *testing.T) {
	db := newDB(t, []mbtiles.Tile{
		{Z: 3, X: 0, Y: 0, Data: roadTile(t, "track")},
		{Z: 3, X: 1, Y: 0, Data: roadTile(t, "motorway")},
	})
	rules, err := CompileRules([]config.Rule{{Layer: "water", Action: "remove"}})
	if err != nil {
		t.Fatal(err)
	}
	st, err := Remove(db, rules, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if st.Changed != 2 || st.Deleted != 0 {
		t.Fatalf("stats = %+v", st)
	}

	rules, _ = CompileRules([]config.Rule{{Layer: "transportation", Action: "remove"}})
	st, err = Remove(db, rules, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if st.Deleted != 2 {
		t.Fatalf("deleted = %d, want 2", st.Deleted)
	}
	if _, ok, _ := db.Get(3, 0, 0); ok {
		t.Error("tile emptied by the rule should be deleted")
	}
}

func TestCompileRulesRejectsBadInput(t *testing.T) {
	cases := []config.Rule{
		{Layer: "", Action: "remove"},
		{Layer: "x", Action: "hide"},
		{Layer: "x", Zoom: []int{5}},
		{Layer: "x", Zoom: []int{9, 3}},
	}
	for i, r := range cases {
		if _, err := CompileRules([]config.Rule{r}); err == nil {
			t.Errorf("case %d: expected an error", i)
		}
	}
}

func TestGzipRoundTrip(t *testing.T) {
	in := []byte("hello tiles")
	z, err := gzipBytes(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := gunzipIfNeeded(z)
	if err != nil || !bytes.Equal(out, in) {
		t.Fatalf("round trip = %q, %v", out, err)
	}
}
