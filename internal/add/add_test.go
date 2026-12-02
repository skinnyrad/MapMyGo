package add

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/geojson"

	"mapmygo/internal/classify"
	"mapmygo/internal/config"
	"mapmygo/internal/create"
	"mapmygo/internal/mbtiles"
)

// tile builds a gzipped tile; each feature is a point in the named layer with a
// class property.
func tile(t *testing.T, layers map[string][]string) []byte {
	t.Helper()
	fc := map[string]*geojson.FeatureCollection{}
	for name, classes := range layers {
		c := geojson.NewFeatureCollection()
		for i, class := range classes {
			f := geojson.NewFeature(orb.Point{float64(100 + i), float64(200)})
			f.Properties["class"] = class
			c.Append(f)
		}
		fc[name] = c
	}
	ls := mvt.NewLayers(fc)
	raw, err := mvt.Marshal(ls)
	if err != nil {
		t.Fatal(err)
	}
	data, err := gzipBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func counts(t *testing.T, data []byte) map[string]int {
	t.Helper()
	ls, err := decodeTile(data)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, l := range ls {
		out[l.Name] = len(l.Features)
	}
	return out
}

func TestMergeTilesUnitesLayersAndDedupes(t *testing.T) {
	old := tile(t, map[string][]string{"road": {"a", "b"}})
	added := tile(t, map[string][]string{"road": {"a", "c"}, "water": {"ocean"}})

	merged, changed, err := mergeTiles(old, added)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	got := counts(t, merged)
	// "a" is at the same place with the same properties in both: kept once.
	// "c" is at index 1, where the old tile has "b": a different feature.
	if got["road"] != 3 || got["water"] != 1 {
		t.Fatalf("got %v", got)
	}
}

func TestMergeTilesSameDataTwiceChangesNothing(t *testing.T) {
	old := tile(t, map[string][]string{"road": {"a", "b"}, "water": {"x"}})
	merged, changed, err := mergeTiles(old, old)
	if err != nil {
		t.Fatal(err)
	}
	if changed || string(merged) != string(old) {
		t.Fatal("identical data must leave the tile as it was")
	}
}

func newTarget(t *testing.T, tiles ...mbtiles.Tile) *mbtiles.DB {
	t.Helper()
	db, err := mbtiles.Create(filepath.Join(t.TempDir(), "t.mbtiles"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Put(tiles); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestResolveModes(t *testing.T) {
	existing := mbtiles.Tile{Z: 1, X: 0, Y: 0, Data: tile(t, map[string][]string{"road": {"a"}})}
	db := newTarget(t, existing)
	incoming := []mbtiles.Tile{
		{Z: 1, X: 0, Y: 0, Data: tile(t, map[string][]string{"road": {"b"}, "water": {"w"}})},
		{Z: 1, X: 1, Y: 0, Data: tile(t, map[string][]string{"road": {"n"}})},
	}

	puts, st, err := resolve(db, append([]mbtiles.Tile(nil), incoming...), Replace, 2)
	if err != nil || len(puts) != 2 || st.added != 2 {
		t.Fatalf("replace: %v %+v %v", len(puts), st, err)
	}

	puts, st, err = resolve(db, append([]mbtiles.Tile(nil), incoming...), Skip, 2)
	if err != nil || len(puts) != 1 || puts[0].X != 1 || st.skipped != 1 || st.added != 1 {
		t.Fatalf("skip: %v %+v %v", puts, st, err)
	}

	puts, st, err = resolve(db, append([]mbtiles.Tile(nil), incoming...), Merge, 2)
	if err != nil || len(puts) != 2 || st.merged != 1 || st.added != 1 {
		t.Fatalf("merge: %v %+v %v", len(puts), st, err)
	}
	if c := counts(t, puts[0].Data); c["road"] != 2 || c["water"] != 1 {
		t.Fatalf("merged tile has %v", c)
	}
}

func TestResolveConflict(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", Merge}, {"merge", Merge}, {"replace", Replace}, {"skip", Skip},
	} {
		if got := ResolveConflict(c.in); got != c.want {
			t.Errorf("ResolveConflict(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestWidenMetadata(t *testing.T) {
	db := newTarget(t)
	if err := db.SetMetadata(map[string]string{
		"name":    "keep me",
		"bounds":  "-88.0,30.0,-85.0,35.0",
		"minzoom": "2",
		"maxzoom": "10",
		"json":    `{"vector_layers":[{"id":"transportation","fields":{"class":"String","ref":"String"},"minzoom":4,"maxzoom":10}],"extra":1}`,
	}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.MinZoom, cfg.MaxZoom = 0, 12
	enabled := make([]bool, len(classify.Kinds))
	for i := range enabled {
		enabled[i] = true
	}
	res := create.Result{Bounds: [4]float64{-86, 34, -81, 37}, HasBounds: true, Enabled: enabled, MinZoom: make([]int, len(enabled))}

	if err := widenMetadata(db, cfg, res, false); err != nil {
		t.Fatal(err)
	}
	meta, _ := db.Metadata()
	if meta["name"] != "keep me" {
		t.Errorf("name changed: %q", meta["name"])
	}
	if meta["bounds"] != "-88.0000000,30.0000000,-81.0000000,37.0000000" {
		t.Errorf("bounds = %q", meta["bounds"])
	}
	if meta["minzoom"] != "0" || meta["maxzoom"] != "12" {
		t.Errorf("zoom = %s-%s", meta["minzoom"], meta["maxzoom"])
	}
	var doc struct {
		Extra  int `json:"extra"`
		Layers []struct {
			ID      string         `json:"id"`
			Fields  map[string]any `json:"fields"`
			MinZoom int            `json:"minzoom"`
			MaxZoom int            `json:"maxzoom"`
		} `json:"vector_layers"`
	}
	if err := json.Unmarshal([]byte(meta["json"]), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Extra != 1 {
		t.Error("unknown json keys must be kept")
	}
	for _, l := range doc.Layers {
		if l.ID == "transportation" {
			if _, ok := l.Fields["ref"]; !ok || l.MinZoom != 0 || l.MaxZoom != 12 {
				t.Errorf("transportation layer = %+v", l)
			}
			return
		}
	}
	t.Error("transportation layer missing")
}
