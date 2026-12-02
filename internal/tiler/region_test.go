package tiler

import (
	"bytes"
	"testing"

	"github.com/paulmach/orb"
)

// With a region, zooms up to RegionZoom are written as without one, and finer
// zooms only inside the region, with the same bytes there.
func TestRegionLimitsFineZooms(t *testing.T) {
	sea := testFeature{
		kind: kindOf(t, "water", "ocean"),
		geom: orb.Polygon{{{0.1, 0.1}, {0.9, 0.1}, {0.9, 0.9}, {0.1, 0.9}, {0.1, 0.1}}},
	}
	road := testFeature{
		kind: kindOf(t, "transportation", "motorway"),
		geom: orb.LineString{{0.2, 0.2}, {0.8, 0.8}},
	}
	feats := []testFeature{sea, road}
	collect := func(opts Options) map[[3]int][]byte {
		out := map[[3]int][]byte{}
		opts.MinZoom, opts.MaxZoom, opts.Workers, opts.SplitLimit = 0, 11, 4, 50
		run(t, feats, opts, func(tl Tile) error {
			out[[3]int{tl.Z, tl.X, tl.Y}] = tl.Data
			return nil
		})
		return out
	}
	region := [4]float64{0.50, 0.50, 0.52, 0.52}
	const coarse = 6
	all := collect(Options{})
	got := collect(Options{Region: &region, RegionZoom: coarse})

	want := map[[3]int][]byte{}
	for k, v := range all {
		z := k[0]
		if z <= coarse {
			want[k] = v
			continue
		}
		lim, _ := Options{Region: &region, RegionZoom: coarse}.regionTiles(z)
		if k[1] >= lim.x0 && k[1] <= lim.x1 && k[2] >= lim.y0 && k[2] <= lim.y1 {
			want[k] = v
		}
	}
	if len(got) != len(want) {
		t.Fatalf("%d tiles, want %d (unrestricted run has %d)", len(got), len(want), len(all))
	}
	for k, v := range want {
		if g, ok := got[k]; !ok || !bytes.Equal(g, v) {
			t.Fatalf("tile %v differs or is missing", k)
		}
	}
	if len(got) >= len(all)/2 {
		t.Fatalf("region did not cut the output: %d of %d tiles", len(got), len(all))
	}
}
