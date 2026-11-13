package osm

import (
	"testing"

	"github.com/paulmach/orb"
)

func ring(minX, minY, maxX, maxY float64, positive bool) landRing {
	pts := []orb.Point{{minX, minY}, {maxX, minY}, {maxX, maxY}, {minX, maxY}, {minX, minY}}
	if signedArea(pts) < 0 == positive { // want the other way round
		for i, j := 0, len(pts)-1; i < j; i, j = i+1, j-1 {
			pts[i], pts[j] = pts[j], pts[i]
		}
	}
	return landRing{pts: pts, box: orb.Ring(pts).Bound()}
}

func TestIsWorldOutline(t *testing.T) {
	world := ring(0, 0.05, 1, 0.95, true)
	if !isWorldOutline([]landRing{world, ring(0.4, 0.4, 0.5, 0.5, false)}) {
		t.Error("a world-sized outer ring with a hole is a world outline")
	}
	if isWorldOutline([]landRing{world}) {
		t.Error("a world-sized ring with no holes is not an outline minus land")
	}
	if isWorldOutline([]landRing{ring(0.40, 0.40, 0.41, 0.41, true), ring(0.402, 0.402, 0.404, 0.404, false)}) {
		t.Error("a small water polygon with an island is not a world outline")
	}
}

func TestAddWaterPolygonsKeepsIslandsAndSkipsFarAway(t *testing.T) {
	d := &Data{}
	area := orb.Bound{Min: orb.Point{0.4, 0.4}, Max: orb.Point{0.5, 0.5}}
	near := ring(0.42, 0.42, 0.45, 0.45, true)
	island := ring(0.43, 0.43, 0.44, 0.44, false)
	far := ring(0.8, 0.8, 0.9, 0.9, true)
	otherIsland := ring(0.82, 0.82, 0.83, 0.83, false)

	n := d.addWaterPolygons(7, []landRing{near, island, far, otherIsland}, area)
	if n != 1 || len(d.mem) != 1 {
		t.Fatalf("added %d polygons, want only the one near the area", n)
	}
	poly := d.mem[0].Geom.(orb.Polygon)
	if len(poly) != 2 {
		t.Errorf("polygon has %d rings, want the outline plus its island", len(poly))
	}
	if d.mem[0].Kind != 7 {
		t.Errorf("kind = %d", d.mem[0].Kind)
	}
}
