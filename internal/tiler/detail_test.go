package tiler

import (
	"math"
	"testing"

	"github.com/paulmach/orb"
)

func TestDetailPolicyTable(t *testing.T) {
	road := kindOf(t, "transportation", "primary")
	water := kindOf(t, "water", "lake")
	river := kindOf(t, "waterway", "river")
	bldg := kindOf(t, "building", "building")
	for _, tc := range []struct {
		name string
		kind uint8
		z    int
		want bool // simplified?
	}{
		{"road z12", road, 12, true}, {"road z13", road, 13, false}, {"road z14", road, 14, false},
		{"water z11", water, 11, true}, {"water z12", water, 12, false},
		{"waterway z11", river, 11, true}, {"waterway z12", river, 12, false},
		{"building z12", bldg, 12, true}, {"building z13", bldg, 13, false},
	} {
		if got := tolSqAt(tc.kind, tc.z) > 0; got != tc.want {
			t.Errorf("%s: simplified = %v, want %v", tc.name, got, tc.want)
		}
	}
	// Small polygons are kept at every zoom, as tilemaker keeps them: only a
	// collapsed outline is dropped.
	for z := 0; z <= 14; z++ {
		if minAreaAt(z) != degenerateArea {
			t.Errorf("z%d keeps polygons from %v square units, want %v", z, minAreaAt(z), degenerateArea)
		}
	}
}

// inTile places a point given in tile units of tile (z, tx, ty) in world coordinates.
func inTile(z, tx, ty int, u, v float64) orb.Point {
	scale := math.Ldexp(1, z)
	return orb.Point{(float64(tx) + u/extent) / scale, (float64(ty) + v/extent) / scale}
}

func vertices(g orb.Geometry) int {
	switch v := g.(type) {
	case orb.LineString:
		return len(v)
	case orb.MultiLineString:
		n := 0
		for _, l := range v {
			n += len(l)
		}
		return n
	}
	return -1
}

// A road with a small wiggle (3 units, under the low-zoom tolerance of 8) keeps
// every vertex at zoom 14 and is straightened at zoom 10.
func TestLinesKeepTheirDetailAtFullZoomOnly(t *testing.T) {
	road := kindOf(t, "transportation", "primary")
	const n = 60
	enc := newEncoder()
	counts := map[int]int{}
	for _, z := range []int{10, 12, 13, 14} {
		tx, ty := 1<<(z-1), 1<<(z-1)
		var l orb.LineString
		for i := 0; i < n; i++ {
			l = append(l, inTile(z, tx, ty, 100+float64(i)*14, 2000+3*float64(i%2)))
		}
		src := attrSource{kinds: []uint8{road}, attrs: []uint8{0}, names: []string{""}, geoms: []orb.Geometry{l}}
		raw := enc.encode(src, z, tx, ty, []uint32{0})
		feats := canon(t, raw)["transportation"]
		if len(feats) != 1 {
			t.Fatalf("z%d: %d features", z, len(feats))
		}
		counts[z] = vertices(feats[0].([2]any)[0].(orb.Geometry))
	}
	if counts[13] != n || counts[14] != n {
		t.Errorf("vertices at z13 and z14 = %d and %d, want all %d", counts[13], counts[14], n)
	}
	if counts[10] >= n/2 || counts[12] >= n/2 {
		t.Errorf("vertices at z10 and z12 = %d and %d; the wiggle should have been simplified away", counts[10], counts[12])
	}
}

// A 5 x 5 unit building (25 square units) is kept at every zoom: a small feature
// is not dropped for being small.
func TestTinyBuildingsAreKeptAtEveryZoom(t *testing.T) {
	bldg := kindOf(t, "building", "building")
	enc := newEncoder()
	present := map[int]bool{}
	for _, z := range []int{10, 12, 13, 14} {
		tx, ty := 1<<(z-1), 1<<(z-1)
		sq := orb.Polygon{{
			inTile(z, tx, ty, 500, 500), inTile(z, tx, ty, 505, 500), inTile(z, tx, ty, 505, 505),
			inTile(z, tx, ty, 500, 505), inTile(z, tx, ty, 500, 500),
		}}
		src := attrSource{kinds: []uint8{bldg}, attrs: []uint8{0}, names: []string{""}, geoms: []orb.Geometry{sq}}
		present[z] = len(canon(t, enc.encode(src, z, tx, ty, []uint32{0}))["building"]) == 1
	}
	for _, z := range []int{10, 12, 13, 14} {
		if !present[z] {
			t.Errorf("a 25 unit² building was dropped at zoom %d: %v", z, present)
		}
	}
}

// A small polygon survives simplification: a 6 unit wide playground at zoom 11 is
// within the simplification tolerance of a line, but is still a (small) polygon.
func TestSmallPolygonsSurviveSimplification(t *testing.T) {
	kind := kindOf(t, "landuse", "playground")
	z, tx, ty := 11, 1<<10, 1<<10
	sq := orb.Polygon{{
		inTile(z, tx, ty, 500, 500), inTile(z, tx, ty, 506, 500), inTile(z, tx, ty, 506, 506),
		inTile(z, tx, ty, 500, 506), inTile(z, tx, ty, 500, 500),
	}}
	src := attrSource{kinds: []uint8{kind}, attrs: []uint8{0}, names: []string{""}, geoms: []orb.Geometry{sq}}
	got := canon(t, newEncoder().encode(src, z, tx, ty, []uint32{0}))["landuse"]
	if len(got) != 1 {
		t.Fatalf("a 6 unit playground at zoom %d: %d features, want 1", z, len(got))
	}
	poly, ok := got[0].([2]any)[0].(orb.Polygon)
	if !ok || len(poly[0]) < 4 {
		t.Errorf("geometry = %v", got[0])
	}
	// A big shape is still simplified: a wiggle under the tolerance goes.
	var ring orb.Ring
	for i := 0; i <= 40; i++ {
		ring = append(ring, inTile(z, tx, ty, 100+float64(i)*50, 1000+3*float64(i%2)))
	}
	ring = append(ring, inTile(z, tx, ty, 2100, 2500), inTile(z, tx, ty, 100, 2500), ring[0])
	src = attrSource{kinds: []uint8{kind}, attrs: []uint8{0}, names: []string{""}, geoms: []orb.Geometry{orb.Polygon{ring}}}
	got = canon(t, newEncoder().encode(src, z, tx, ty, []uint32{0}))["landuse"]
	if len(got) != 1 {
		t.Fatalf("big polygon: %d features", len(got))
	}
	if n := len(got[0].([2]any)[0].(orb.Polygon)[0]); n >= len(ring) {
		t.Errorf("a big polygon was not simplified: %d of %d points", n, len(ring))
	}
}

// Collapsed outlines are still dropped at full detail.
func TestDegeneratePolygonsAreDroppedAtFullDetail(t *testing.T) {
	bldg := kindOf(t, "building", "building")
	z, tx, ty := 14, 1<<13, 1<<13
	sliver := orb.Polygon{{
		inTile(z, tx, ty, 500, 500), inTile(z, tx, ty, 600, 500), inTile(z, tx, ty, 600, 500.005),
		inTile(z, tx, ty, 500, 500.005), inTile(z, tx, ty, 500, 500),
	}} // 100 x 0.005 units: 0.5 square units
	src := attrSource{kinds: []uint8{bldg}, attrs: []uint8{0}, names: []string{""}, geoms: []orb.Geometry{sliver}}
	if got := canon(t, newEncoder().encode(src, z, tx, ty, []uint32{0}))["building"]; len(got) != 0 {
		t.Errorf("a half unit² sliver was kept: %v", got)
	}
}

// Tilemaker simplifies by 0.0003 degrees of longitude at the last zoom below
// simplify_below, doubling for each zoom out: 14 tile units for the layers that
// are simplified below zoom 13, 7 for those that stop at zoom 12.
func TestSimplifyToleranceIsTilemakers(t *testing.T) {
	road := kindOf(t, "transportation", "primary")
	water := kindOf(t, "water", "lake")
	if got := math.Sqrt(tolSqAt(road, 12)); math.Abs(got-13.98) > 0.05 {
		t.Errorf("road tolerance = %v units, want about 14", got)
	}
	if got := math.Sqrt(tolSqAt(water, 11)); math.Abs(got-6.99) > 0.05 {
		t.Errorf("water tolerance = %v units, want about 7", got)
	}
	// The same number of units at every zoom below, because the level doubles as the unit does.
	if tolSqAt(road, 8) != tolSqAt(road, 12) {
		t.Error("the tolerance in tile units changes with the zoom")
	}
}
