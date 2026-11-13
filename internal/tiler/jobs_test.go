package tiler

import (
	"math"
	"math/rand"
	"reflect"
	"sort"
	"strconv"
	"testing"

	"github.com/paulmach/orb"

	"mapmygo/internal/classify"
)

// mixedSource returns the random features of randomSource plus many polygons
// too small to draw, which the planner is allowed to skip.
func mixedSource(seed int64) attrSource {
	s := randomSource(seed, 300)
	b := bigSource(seed+1, 20)
	s.kinds = append(s.kinds, b.kinds...)
	s.attrs = append(s.attrs, b.attrs...)
	s.names = append(s.names, b.names...)
	s.geoms = append(s.geoms, b.geoms...)

	r := rand.New(rand.NewSource(seed + 2))
	var area uint8
	for i, k := range classify.Kinds {
		if k.Geom == classify.Area {
			area = uint8(i)
			break
		}
	}
	for i := 0; i < 400; i++ {
		cx, cy := 0.3+0.004*r.Float64(), 0.4+0.004*r.Float64()
		d := math.Pow(10, -7+2.5*r.Float64()) // 1e-7 .. 3e-5 world units: sub-pixel up to a few pixels
		s.kinds = append(s.kinds, area)
		s.attrs = append(s.attrs, 0)
		s.names = append(s.names, "")
		s.geoms = append(s.geoms, orb.Polygon{{{cx, cy}, {cx + d, cy}, {cx + d, cy + d}, {cx, cy + d}, {cx, cy}}})
	}
	return s
}

func collect(t *testing.T, src Source, opts Options) map[[3]int][]byte {
	t.Helper()
	enabled, minZ := allKinds()
	opts.KindEnabled, opts.KindMinZoom = enabled, minZ
	got := map[[3]int][]byte{}
	_, err := Generate(src, opts, func(tile Tile) error {
		k := [3]int{tile.Z, tile.X, tile.Y}
		if _, dup := got[k]; dup {
			t.Errorf("tile %v was produced twice", k)
		}
		got[k] = tile.Data
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func sameTiles(t *testing.T, name string, want, got map[[3]int][]byte) {
	t.Helper()
	if len(want) != len(got) {
		t.Errorf("%s: %d tiles, want %d", name, len(got), len(want))
	}
	var diff [][3]int
	for k, w := range want {
		if g, ok := got[k]; !ok || !reflect.DeepEqual(w, g) {
			diff = append(diff, k)
		}
	}
	sort.Slice(diff, func(i, j int) bool { return diff[i][0] < diff[j][0] })
	if len(diff) > 0 {
		t.Errorf("%s: %d tiles differ or are missing, first %v", name, len(diff), diff[:min(5, len(diff))])
	}
}

func TestSplittingJobsChangesNothing(t *testing.T) {
	src := mixedSource(11)
	base := Options{MinZoom: 0, MaxZoom: 13, Workers: 4, SplitLimit: 1 << 30} // nothing is split
	want := collect(t, src, base)
	if len(want) < 100 {
		t.Fatalf("only %d tiles: the test is not exercising enough", len(want))
	}
	for _, limit := range []int{4000, 300, 40, 1} {
		opts := base
		opts.SplitLimit = limit
		sameTiles(t, "split limit "+itoa(limit), want, collect(t, src, opts))
	}
	// And the default, which picks its own limit.
	opts := base
	opts.SplitLimit = 0
	sameTiles(t, "default limit", want, collect(t, src, opts))
}

func TestSkippingTinyPolygonsChangesNothing(t *testing.T) {
	src := mixedSource(12)
	opts := Options{MinZoom: 0, MaxZoom: 13, Workers: 3, SplitLimit: 200}
	earlyOut = false
	want := collect(t, src, opts)
	earlyOut = true
	got := collect(t, src, opts)
	sameTiles(t, "early out", want, got)
}

func TestSplittingWithAMinimumZoom(t *testing.T) {
	// A job that starts below its cell's zoom must still cover its tiles once.
	src := mixedSource(13)
	base := Options{MinZoom: 11, MaxZoom: 13, Workers: 3, SplitLimit: 1 << 30}
	want := collect(t, src, base)
	opts := base
	opts.SplitLimit = 50
	sameTiles(t, "min zoom 11", want, collect(t, src, opts))
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestGroupTilesMatchesNaive(t *testing.T) {
	src := mixedSource(14)
	list := make([]uint32, src.Len())
	for i := range list {
		list[i] = uint32(i)
	}
	enabled, minZ := allKinds()
	_ = enabled
	for _, z := range []int{9, 11, 13} {
		scale := math.Ldexp(1, z)
		// A block that cuts through the features, so clamping is exercised.
		r := rect{int(0.3*scale) + 1, int(0.3*scale) + 9, int(0.4*scale) - 2, int(0.4*scale) + 7}
		g := groupTiles(src, z, list, r, visibility{kindMin: minZ})

		want := map[[2]int][]uint32{}
		unit := scale * extent
		for _, i := range list {
			if !wanted(src, visibility{kindMin: minZ}, i, z, unit) {
				continue
			}
			x0, x1, y0, y1 := tileRange(src.Box(int(i)), z, int(scale)-1)
			for x := max(x0, r.x0); x <= min(x1, r.x1); x++ {
				for y := max(y0, r.y0); y <= min(y1, r.y1); y++ {
					want[[2]int{x, y}] = append(want[[2]int{x, y}], i)
				}
			}
		}
		h := r.height()
		seen := 0
		for tIdx := 0; tIdx+1 < len(g.start); tIdx++ {
			k := [2]int{r.x0 + tIdx/h, r.y0 + tIdx%h}
			got := g.ids[g.start[tIdx]:g.start[tIdx+1]]
			if len(got) == 0 && len(want[k]) == 0 {
				continue
			}
			seen++
			if !reflect.DeepEqual(append([]uint32(nil), got...), want[k]) {
				t.Fatalf("z%d tile %v: got %v want %v", z, k, got, want[k])
			}
		}
		if seen != len(want) {
			t.Errorf("z%d: %d non-empty tiles, want %d", z, seen, len(want))
		}
		if seen == 0 {
			t.Errorf("z%d: nothing grouped; the test is not exercising anything", z)
		}
	}
}

func TestWantedOnlyDropsPolygonsThatCannotSurvive(t *testing.T) {
	var area, line uint8
	for i, k := range classify.Kinds {
		if k.Geom == classify.Area && area == 0 {
			area = uint8(i)
		}
		if k.Geom == classify.Line && line == 0 {
			line = uint8(i)
		}
	}
	z := 6 // the float32 margin is a fraction of a unit here, under degenerateArea
	unit := math.Ldexp(1, z) * extent
	tiny := 0.0      // a point-sized polygon: its box, with the margin, is under degenerateArea
	big := 20 / unit // 20 units across: area 400
	mk := func(kind uint8, d float64) attrSource {
		g := orb.Polygon{{{0.3, 0.4}, {0.3 + d, 0.4}, {0.3 + d, 0.4 + d}, {0.3, 0.4 + d}, {0.3, 0.4}}}
		return attrSource{kinds: []uint8{kind}, attrs: []uint8{0}, names: []string{""}, geoms: []orb.Geometry{g}}
	}
	_, minZ := allKinds()
	if wanted(mk(area, tiny), visibility{kindMin: minZ}, 0, z, unit) {
		t.Error("a point-sized polygon should be skipped")
	}
	if !wanted(mk(area, big), visibility{kindMin: minZ}, 0, z, unit) {
		t.Error("a 20-unit polygon must be kept")
	}
	// A line of the same size is still drawn: only polygons have a minimum area.
	if !wanted(mk(line, tiny), visibility{kindMin: minZ}, 0, z, unit) {
		t.Error("a short line must be kept")
	}
	// A polygon right at the limit is kept: the margin only ever keeps more.
	edge := math.Sqrt(degenerateArea) / unit
	if !wanted(mk(area, edge), visibility{kindMin: minZ}, 0, z, unit) {
		t.Error("a polygon exactly at the minimum area must be kept")
	}
	if !wanted(mk(area, 3/unit), visibility{kindMin: minZ}, 0, z, unit) {
		t.Error("a 3-unit polygon must be kept: small polygons are not dropped")
	}
}

func TestPlanRootZoomPartsCoverTheRegionOnce(t *testing.T) {
	src := mixedSource(15)
	list := make([]uint32, src.Len())
	for i := range list {
		list[i] = uint32(i)
	}
	_, minZ := allKinds()
	opts := Options{Workers: 4, KindMinZoom: minZ, SplitLimit: 30}
	for _, z := range []int{4, 7, 9} {
		jobs := planRootZoom(src, opts, list, z)
		if z >= 7 && len(jobs) < 2 {
			t.Errorf("z%d: %d part(s); the limit should have split it", z, len(jobs))
		}
		seen := map[[2]int]int{}
		for _, j := range jobs {
			for x := j.r.x0; x <= j.r.x1; x++ {
				for y := j.r.y0; y <= j.r.y1; y++ {
					seen[[2]int{x, y}]++
				}
			}
		}
		for k, n := range seen {
			if n != 1 {
				t.Fatalf("z%d tile %v is in %d parts", z, k, n)
			}
		}
	}
}

func TestSmallLimitReallySplits(t *testing.T) {
	src := mixedSource(16)
	count := func(limit int) int {
		opts := Options{MinZoom: 0, MaxZoom: 13, Workers: 4, SplitLimit: limit}
		_, minZ := allKinds()
		opts.KindMinZoom = minZ
		rootList := make([]uint32, src.Len())
		for i := range rootList {
			rootList[i] = uint32(i)
		}
		const bz = 9
		side := 1 << bz
		buckets := make([][]uint32, side*side)
		for _, i := range rootList {
			x0, x1, y0, y1 := tileRange(src.Box(int(i)), bz, side-1)
			for bx := x0; bx <= x1; bx++ {
				for by := y0; by <= y1; by++ {
					buckets[bx*side+by] = append(buckets[bx*side+by], i)
				}
			}
		}
		return len(planJobs(src, opts, rootList, buckets, bz, bz-1))
	}
	whole, split := count(1<<30), count(40)
	if split < 3*whole {
		t.Errorf("jobs: %d unsplit, %d with a limit of 40; the limit should multiply them", whole, split)
	}
}
