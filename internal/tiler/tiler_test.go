package tiler

import (
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"

	"mapmygo/internal/classify"
	"mapmygo/internal/source"
)

// sliceSource serves features from memory for tests.
type sliceSource struct {
	feats []testFeature
}

type testFeature struct {
	kind uint8
	geom orb.Geometry
}

func (s sliceSource) Len() int                { return len(s.feats) }
func (s sliceSource) Kind(i int) uint8        { return s.feats[i].kind }
func (s sliceSource) Attr(i int) uint8        { return 0 }
func (s sliceSource) AreaZoom(i int) int      { return 0 }
func (s sliceSource) Geom(i int) orb.Geometry { return s.feats[i].geom }
func (s sliceSource) Name(i int) string       { return "" }
func (s sliceSource) Extras(i int) []byte     { return nil }
func (s sliceSource) Box(i int) [4]float32 {
	b := s.feats[i].geom.Bound()
	return [4]float32{float32(b.Min[0]), float32(b.Min[1]), float32(b.Max[0]), float32(b.Max[1])}
}

func run(t *testing.T, feats []testFeature, opts Options, emit func(Tile) error) Stats {
	t.Helper()
	enabled, minZ := allKinds()
	if opts.KindEnabled == nil {
		opts.KindEnabled, opts.KindMinZoom = enabled, minZ
	}
	st, err := Generate(sliceSource{feats: feats}, opts, emit)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func allKinds() ([]bool, []int) {
	enabled := make([]bool, len(classify.Kinds))
	minZ := make([]int, len(classify.Kinds))
	for i := range enabled {
		enabled[i] = true
	}
	return enabled, minZ
}

func kindOf(t *testing.T, layer, class string) uint8 {
	t.Helper()
	i, ok := classify.KindIndex(layer, class)
	if !ok {
		t.Fatalf("no kind %s/%s", layer, class)
	}
	return i
}

func TestGenerateSplitsLineAcrossTiles(t *testing.T) {
	// A road that crosses the middle of a zoom 1 world: it touches all four tiles.
	road := testFeature{
		kind: kindOf(t, "transportation", "primary"),
		geom: orb.LineString{{0.25, 0.5}, {0.75, 0.5}},
	}
	var got []Tile
	run(t, []testFeature{road}, Options{MinZoom: 1, MaxZoom: 1, Workers: 2}, func(t Tile) error {
		got = append(got, t)
		return nil
	})
	if len(got) != 2 {
		t.Fatalf("tiles = %d, want 2 (the line sits on the seam between the top and bottom rows)", len(got))
	}
	for _, tile := range got {
		raw, err := source.Decompress(tile.Data, source.EncodingGzip)
		if err != nil {
			t.Fatal(err)
		}
		layers, err := mvt.Unmarshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		if len(layers) != 1 || layers[0].Name != "transportation" || len(layers[0].Features) != 1 {
			t.Fatalf("tile %d/%d/%d layers = %+v", tile.Z, tile.X, tile.Y, layers)
		}
		if layers[0].Features[0].Properties["class"] != "primary" {
			t.Errorf("class = %v", layers[0].Features[0].Properties["class"])
		}
	}
}

func TestBucketZoomTilesAreComplete(t *testing.T) {
	// A small square crossing a zoom 6 bucket edge must produce tiles in both buckets at zoom 8.
	sq := testFeature{
		kind: kindOf(t, "building", "building"),
		geom: orb.Polygon{{{0.49, 0.49}, {0.51, 0.49}, {0.51, 0.51}, {0.49, 0.51}, {0.49, 0.49}}},
	}
	seen := map[[3]int]bool{}
	run(t, []testFeature{sq}, Options{MinZoom: 8, MaxZoom: 8, Workers: 4}, func(t Tile) error {
		seen[[3]int{t.Z, t.X, t.Y}] = true
		return nil
	})
	want := 0
	for x := 0; x < 256; x++ {
		for y := 0; y < 256; y++ {
			if seen[[3]int{8, x, y}] {
				want++
			}
		}
	}
	// 0.49..0.51 covers tiles 125..130 on each axis at zoom 8: 6 x 6 = 36,
	// and the set must include tiles on both sides of the bucket edge at x=128.
	if want != 36 || !seen[[3]int{8, 127, 128}] || !seen[[3]int{8, 128, 128}] {
		t.Fatalf("tiles at z8 = %d, want 36 with tiles on both sides of the x=128 bucket edge", want)
	}
}

func TestMinZoomIsRespected(t *testing.T) {
	f := testFeature{
		kind: kindOf(t, "transportation", "motorway"),
		geom: orb.LineString{{0.1, 0.1}, {0.2, 0.2}},
	}
	enabled, minZ := allKinds()
	minZ[f.kind] = 4
	var zooms []int
	run(t, []testFeature{f}, Options{MinZoom: 0, MaxZoom: 5, Workers: 1, KindEnabled: enabled, KindMinZoom: minZ}, func(t Tile) error {
		zooms = append(zooms, t.Z)
		return nil
	})
	for _, z := range zooms {
		if z < 4 {
			t.Fatalf("tile emitted below the kind's minimum zoom: z%d", z)
		}
	}
	if len(zooms) == 0 {
		t.Fatal("no tiles emitted at or above minzoom")
	}
}

func TestDisabledLayerIsSkipped(t *testing.T) {
	f := testFeature{
		kind: kindOf(t, "building", "building"),
		geom: orb.Polygon{{{0.1, 0.1}, {0.2, 0.1}, {0.2, 0.2}, {0.1, 0.2}, {0.1, 0.1}}},
	}
	enabled, minZ := allKinds()
	enabled[f.kind] = false
	n := 0
	run(t, []testFeature{f}, Options{MinZoom: 14, MaxZoom: 14, Workers: 1, KindEnabled: enabled, KindMinZoom: minZ}, func(Tile) error {
		n++
		return nil
	})
	if n != 0 {
		t.Fatalf("disabled layer produced %d tiles", n)
	}
}
