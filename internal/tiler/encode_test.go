package tiler

import (
	"math"
	"math/rand"
	"reflect"
	"sort"
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"

	"mapmygo/internal/classify"
)

// attrSource is a Source with per-feature attributes and names.
type attrSource struct {
	kinds  []uint8
	attrs  []uint8
	names  []string
	geoms  []orb.Geometry
	areas  []uint8  // area zooms, by feature; shorter means 0 for the rest
	extras [][]byte // by feature; shorter means none for the rest
}

func (s attrSource) Len() int         { return len(s.geoms) }
func (s attrSource) Kind(i int) uint8 { return s.kinds[i] }
func (s attrSource) Attr(i int) uint8 { return s.attrs[i] }
func (s attrSource) AreaZoom(i int) int {
	if i < len(s.areas) {
		return int(s.areas[i])
	}
	return 0
}
func (s attrSource) Name(i int) string { return s.names[i] }
func (s attrSource) Extras(i int) []byte {
	if i < len(s.extras) {
		return s.extras[i]
	}
	return nil
}
func (s attrSource) Geom(i int) orb.Geometry { return s.geoms[i] }
func (s attrSource) Box(i int) [4]float32 {
	b := s.geoms[i].Bound()
	return [4]float32{float32(b.Min[0]), float32(b.Min[1]), float32(b.Max[0]), float32(b.Max[1])}
}

// blob returns a star-shaped closed ring around (cx, cy).
func blob(r *rand.Rand, cx, cy, radius float64, n int) orb.Ring {
	ring := make(orb.Ring, 0, n+1)
	for i := 0; i < n; i++ {
		a := 2 * math.Pi * float64(i) / float64(n)
		d := radius * (0.6 + 0.4*r.Float64())
		ring = append(ring, orb.Point{cx + d*math.Cos(a), cy + d*math.Sin(a)})
	}
	return append(ring, ring[0])
}

func randomSource(seed int64, n int) attrSource {
	r := rand.New(rand.NewSource(seed))
	var byGeom [3][]uint8 // indexed by classify.Geometry: Point, Line, Area
	for i, k := range classify.Kinds {
		byGeom[k.Geom] = append(byGeom[k.Geom], uint8(i))
	}
	var s attrSource
	add := func(kind uint8, g orb.Geometry) {
		s.kinds = append(s.kinds, kind)
		s.attrs = append(s.attrs, uint8(r.Intn(5)))
		name := ""
		if r.Intn(2) == 0 {
			name = []string{"Main St", "Élm", "Oak", "7"}[r.Intn(4)]
		}
		s.names = append(s.names, name)
		s.geoms = append(s.geoms, g)
	}
	pt := func() orb.Point { return orb.Point{0.3 + 0.004*r.Float64(), 0.4 + 0.004*r.Float64()} }
	for i := 0; i < n; i++ {
		switch r.Intn(4) {
		case 0:
			add(byGeom[classify.Point][r.Intn(len(byGeom[classify.Point]))], pt())
		case 1:
			p := pt()
			l := orb.LineString{p}
			step := 0.00002 + 0.0003*r.Float64()
			for k := r.Intn(150) + 2; k > 0; k-- {
				p = orb.Point{p[0] + step*(r.Float64()-0.4), p[1] + step*(r.Float64()-0.5)}
				l = append(l, p)
			}
			add(byGeom[classify.Line][r.Intn(len(byGeom[classify.Line]))], l)
		case 2:
			c := pt()
			rad := 0.00005 + 0.002*r.Float64()
			poly := orb.Polygon{blob(r, c[0], c[1], rad, 5+r.Intn(60))}
			if r.Intn(2) == 0 {
				poly = append(poly, blob(r, c[0], c[1], rad*0.2, 5+r.Intn(10)))
			}
			add(byGeom[classify.Area][r.Intn(len(byGeom[classify.Area]))], poly)
		default:
			c := pt()
			rad := 0.0001 + 0.0015*r.Float64()
			mp := orb.MultiPolygon{
				{blob(r, c[0], c[1], rad, 8+r.Intn(30))},
				{blob(r, c[0]+rad*3, c[1], rad, 8+r.Intn(30))},
			}
			add(byGeom[classify.Area][r.Intn(len(byGeom[classify.Area]))], mp)
		}
	}
	return s
}

// canon decodes a tile into a comparable form: layer name -> features.
func canon(t *testing.T, raw []byte) map[string][]any {
	t.Helper()
	out := map[string][]any{}
	if raw == nil {
		return out
	}
	layers, err := mvt.Unmarshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range layers {
		if l.Extent != extent || l.Version != 2 {
			t.Errorf("layer %s extent=%d version=%d", l.Name, l.Extent, l.Version)
		}
		for _, f := range l.Features {
			props := map[string]any(f.Properties)
			if len(props) == 0 {
				props = nil // a feature without tags: the decoder gives nil or an empty set
			}
			out[l.Name] = append(out[l.Name], [2]any{f.Geometry, props})
		}
	}
	return out
}

func TestEncoderMatchesReference(t *testing.T) {
	// The reference writes one feature per way. Merging lines changes which
	// feature owns a vertex, not which vertices there are (merge_test.go checks
	// that), so compare feature by feature with merging off.
	oldCombine, oldPoints := combineLinesBelow, combinePoints
	combineLinesBelow, combinePoints = 0, false
	defer func() { combineLinesBelow, combinePoints = oldCombine, oldPoints }()
	src := randomSource(1, 400)
	idx := make([]uint32, src.Len())
	for i := range idx {
		idx[i] = uint32(i)
	}
	enc := newEncoder()
	compared, nonEmpty := 0, 0
	for _, z := range []int{6, 9, 11, 13, 14} {
		scale := math.Ldexp(1, z)
		x0, y0 := int(0.3*scale), int(0.4*scale)
		span := min(int(0.004*scale)+1, 12)
		for tx := x0; tx <= x0+span; tx++ {
			for ty := y0; ty <= y0+span; ty++ {
				want, err := refEncodeTile(src, z, tx, ty, idx)
				if err != nil {
					t.Fatal(err)
				}
				got := enc.encode(src, z, tx, ty, idx)
				if (want == nil) != (got == nil) {
					t.Fatalf("tile %d/%d/%d: reference nil=%v, encoder nil=%v", z, tx, ty, want == nil, got == nil)
				}
				w, g := canon(t, want), canon(t, got)
				names := func(m map[string][]any) []string {
					var n []string
					for k := range m {
						n = append(n, k)
					}
					sort.Strings(n)
					return n
				}
				if !reflect.DeepEqual(names(w), names(g)) {
					t.Fatalf("tile %d/%d/%d: layers %v vs %v", z, tx, ty, names(w), names(g))
				}
				for name := range w {
					if len(w[name]) != len(g[name]) {
						t.Fatalf("tile %d/%d/%d layer %s: %d features vs %d", z, tx, ty, name, len(w[name]), len(g[name]))
					}
					for k := range w[name] {
						if !reflect.DeepEqual(w[name][k], g[name][k]) {
							t.Fatalf("tile %d/%d/%d layer %s feature %d differs:\nref: %v\ngot: %v", z, tx, ty, name, k, w[name][k], g[name][k])
						}
					}
				}
				compared++
				if got != nil {
					nonEmpty++
				}
			}
		}
	}
	t.Logf("compared %d tiles (%d non-empty)", compared, nonEmpty)
	if nonEmpty < 50 {
		t.Fatalf("only %d non-empty tiles; the test is not exercising enough", nonEmpty)
	}
}

func BenchmarkEncode(b *testing.B) {
	src := randomSource(2, 400)
	idx := make([]uint32, src.Len())
	for i := range idx {
		idx[i] = uint32(i)
	}
	enc := newEncoder()
	z := 12
	scale := math.Ldexp(1, z)
	tx, ty := int(0.302*scale), int(0.402*scale)
	b.Run("new", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			enc.encode(src, z, tx, ty, idx)
		}
	})
	b.Run("reference", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			refEncodeTile(src, z, tx, ty, idx)
		}
	})
}

// bigSource returns large features, with many points, that span several buckets.
func bigSource(seed int64, n int) attrSource {
	r := rand.New(rand.NewSource(seed))
	var area, line []uint8
	for i, k := range classify.Kinds {
		switch k.Geom {
		case classify.Area:
			area = append(area, uint8(i))
		case classify.Line:
			line = append(line, uint8(i))
		}
	}
	var s attrSource
	add := func(kind uint8, g orb.Geometry) {
		s.kinds = append(s.kinds, kind)
		s.attrs = append(s.attrs, 0)
		s.names = append(s.names, "")
		s.geoms = append(s.geoms, g)
	}
	for i := 0; i < n; i++ {
		cx, cy := 0.3+0.004*r.Float64(), 0.4+0.004*r.Float64()
		switch i % 3 {
		case 0:
			poly := orb.Polygon{blob(r, cx, cy, 0.001+0.004*r.Float64(), 300+r.Intn(400))}
			if r.Intn(2) == 0 {
				poly = append(poly, blob(r, cx, cy, 0.0006, 40))
			}
			add(area[r.Intn(len(area))], poly)
		case 1:
			add(area[r.Intn(len(area))], orb.MultiPolygon{
				{blob(r, cx, cy, 0.002, 200)},
				{blob(r, cx+0.004, cy, 0.002, 200)},
			})
		default:
			p := orb.Point{cx, cy}
			l := orb.LineString{p}
			for k := 0; k < 600; k++ {
				p = orb.Point{p[0] + 0.00002*(r.Float64()-0.3), p[1] + 0.00002*(r.Float64()-0.5)}
				l = append(l, p)
			}
			add(line[r.Intn(len(line))], l)
		}
	}
	return s
}

// summary describes a decoded feature loosely enough to compare two clips of
// the same shape: its type, bounding box, and area or length.
type summary struct {
	kind         string
	minX, minY   float64
	maxX, maxY   float64
	area, length float64
}

func summarize(g orb.Geometry) summary {
	b := g.Bound()
	kind := g.GeoJSONType()
	if kind == "MultiPolygon" {
		kind = "Polygon" // a ring that bridges two parts along the clip edge decodes either way
	}
	s := summary{kind: kind, minX: b.Min[0], minY: b.Min[1], maxX: b.Max[0], maxY: b.Max[1]}
	switch v := g.(type) {
	case orb.Polygon:
		s.area = planarArea(v)
	case orb.MultiPolygon:
		for _, p := range v {
			s.area += planarArea(p)
		}
	case orb.LineString:
		s.length = lineLength(v)
	case orb.MultiLineString:
		for _, l := range v {
			s.length += lineLength(l)
		}
	}
	return s
}

func planarArea(p orb.Polygon) float64 {
	var total float64
	for i, r := range p {
		var a float64
		for k := 1; k < len(r); k++ {
			a += r[k-1][0]*r[k][1] - r[k][0]*r[k-1][1]
		}
		a = math.Abs(a) / 2
		if i == 0 {
			total += a
		} else {
			total -= a
		}
	}
	return total
}

func lineLength(l orb.LineString) float64 {
	var n float64
	for k := 1; k < len(l); k++ {
		n += math.Hypot(l[k][0]-l[k-1][0], l[k][1]-l[k-1][1])
	}
	return n
}

func summaries(t *testing.T, raw []byte) map[string][]summary {
	t.Helper()
	out := map[string][]summary{}
	if raw == nil {
		return out
	}
	layers, err := mvt.Unmarshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range layers {
		for _, f := range l.Features {
			out[l.Name] = append(out[l.Name], summarize(f.Geometry))
		}
	}
	return out
}

func TestPreclippedTilesMatchDirectTiles(t *testing.T) {
	src := bigSource(7, 60)
	idx := make([]uint32, src.Len())
	for i := range idx {
		idx[i] = uint32(i)
	}
	const bz = 9
	enc := newEncoder()
	compared, reduced := 0, 0
	closeTo := func(a, b, tol float64) bool { return math.Abs(a-b) <= tol }
	for _, z := range []int{9, 11, 13} {
		scale := math.Ldexp(1, z)
		x0, y0 := int(0.299*scale), int(0.399*scale)
		span := min(int(0.01*scale)+1, 10)
		caches := map[[2]int]*geomCache{}
		for tx := x0; tx <= x0+span; tx++ {
			for ty := y0; ty <= y0+span; ty++ {
				bx, by := tx>>(z-bz), ty>>(z-bz)
				c := caches[[2]int{bx, by}]
				if c == nil {
					c = newGeomCache(src, bucketClip(bz, bx, by))
					caches[[2]int{bx, by}] = c
				}
				want := summaries(t, enc.encode(src, z, tx, ty, idx))
				got := summaries(t, enc.encode(c, z, tx, ty, idx))
				// Slivers a few units wide simplify to different shapes depending on
				// which vertices the clip left, so only substantial features are
				// compared one to one. A large feature may not go missing or change
				// shape.
				large := func(list []summary) []summary {
					var out []summary
					for _, f := range list {
						if f.area >= 4000 || f.length >= 200 {
							out = append(out, f)
						}
					}
					return out
				}
				for name := range want {
					w, g := large(want[name]), large(got[name])
					if len(w) != len(g) {
						t.Fatalf("tile %d/%d/%d layer %s: %d large features direct, %d pre-clipped", z, tx, ty, name, len(w), len(g))
					}
					for k := range w {
						// A polygon clipped in one step can keep a zero-area edge along the
						// clip boundary that the two-step clip drops, so a polygon's box is
						// not compared; its area is.
						boxDiffers := !closeTo(w[k].minX, g[k].minX, 2) || !closeTo(w[k].maxX, g[k].maxX, 2) ||
							!closeTo(w[k].minY, g[k].minY, 2) || !closeTo(w[k].maxY, g[k].maxY, 2)
						if w[k].kind != g[k].kind || (boxDiffers && w[k].area == 0) ||
							!closeTo(w[k].area, g[k].area, 0.03*w[k].area+12*math.Sqrt(w[k].area+64)) ||
							!closeTo(w[k].length, g[k].length, 0.03*w[k].length+16) {
							t.Fatalf("tile %d/%d/%d layer %s large feature %d:\ndirect:      %+v\npre-clipped: %+v", z, tx, ty, name, k, w[k], g[k])
						}
					}
				}
				compared++
			}
		}
		for _, c := range caches {
			for i, g := range c.geoms {
				if g == nil || pointCount(g) < pointCount(src.Geom(i)) {
					reduced++
				}
			}
		}
	}
	t.Logf("compared %d tiles; %d cached features were reduced by pre-clipping", compared, reduced)
	if reduced == 0 {
		t.Fatal("pre-clipping never reduced a feature; the test is not exercising it")
	}
}
