package tiler

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"

	"mapmygo/internal/classify"
)

// parts is what a tile holds, with the grouping into features taken out: for
// each layer and each set of attributes, every line part (as text), sorted; and
// every polygon and point, which merging must not touch.
type tileParts struct {
	lineParts map[string][]string // "layer|attributes" -> parts
	lineFeats map[string]int      // "layer" -> number of line features
	other     map[string][]string // "layer|attributes" -> non-line geometries, in order
}

func partsOf(t *testing.T, raw []byte) tileParts {
	t.Helper()
	out := tileParts{lineParts: map[string][]string{}, lineFeats: map[string]int{}, other: map[string][]string{}}
	if raw == nil {
		return out
	}
	layers, err := mvt.Unmarshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range layers {
		for _, f := range l.Features {
			var attrs []string
			for k, v := range f.Properties {
				attrs = append(attrs, fmt.Sprintf("%s=%v", k, v))
			}
			sort.Strings(attrs)
			key := l.Name + "|" + strings.Join(attrs, ",")
			switch g := f.Geometry.(type) {
			case orb.LineString:
				out.lineParts[key] = append(out.lineParts[key], fmt.Sprint([]orb.Point(g)))
				out.lineFeats[l.Name]++
			case orb.MultiLineString:
				for _, part := range g {
					out.lineParts[key] = append(out.lineParts[key], fmt.Sprint([]orb.Point(part)))
				}
				out.lineFeats[l.Name]++
			default:
				out.other[key] = append(out.other[key], fmt.Sprint(g))
			}
		}
	}
	for _, v := range out.lineParts {
		sort.Strings(v)
	}
	return out
}

func encodeWith(combine int, src Source, z, tx, ty int, idx []uint32) []byte {
	old := combineLinesBelow
	combineLinesBelow = combine
	defer func() { combineLinesBelow = old }()
	raw := newEncoder().encode(src, z, tx, ty, idx)
	return bytes.Clone(raw)
}

// mergeSource is the random features plus many plain lines of just a few kinds,
// so that a tile is sure to hold several lines with the same attributes. (The
// random lines alone are spread over every road kind, and a tile then rarely has
// two of the same.)
func mergeSource(seed int64) attrSource {
	s := randomSource(seed, 300)
	r := rand.New(rand.NewSource(seed + 100))
	kinds := []uint8{
		classifyKind("transportation", "primary"),
		classifyKind("transportation", "residential"),
		classifyKind("waterway", "stream"),
	}
	for i := 0; i < 500; i++ {
		p := orb.Point{0.3 + 0.004*r.Float64(), 0.4 + 0.004*r.Float64()}
		l := orb.LineString{p}
		step := 0.00001 + 0.0002*r.Float64()
		for k := r.Intn(30) + 2; k > 0; k-- {
			p = orb.Point{p[0] + step*(r.Float64()-0.4), p[1] + step*(r.Float64()-0.5)}
			l = append(l, p)
		}
		s.kinds = append(s.kinds, kinds[r.Intn(len(kinds))])
		s.attrs = append(s.attrs, 0)
		s.names = append(s.names, "")
		s.geoms = append(s.geoms, l)
	}
	return s
}

func classifyKind(layer, name string) uint8 {
	i, ok := classify.KindIndex(layer, name)
	if !ok {
		panic("no kind " + layer + "/" + name)
	}
	return i
}

func allIdx(src Source) []uint32 {
	idx := make([]uint32, src.Len())
	for i := range idx {
		idx[i] = uint32(i)
	}
	return idx
}

func TestMergingKeepsEveryLinePart(t *testing.T) {
	src := mergeSource(21)
	idx := allIdx(src)
	compared, merged := 0, 0
	for _, z := range []int{9, 12, 13} {
		scale := math.Ldexp(1, z)
		x0, y0 := int(0.3*scale), int(0.4*scale)
		for tx := x0; tx <= x0+min(int(0.004*scale)+1, 6); tx++ {
			for ty := y0; ty <= y0+min(int(0.004*scale)+1, 6); ty++ {
				off := partsOf(t, encodeWith(0, src, z, tx, ty, idx))
				on := partsOf(t, encodeWith(14, src, z, tx, ty, idx))
				if !reflect.DeepEqual(off.lineParts, on.lineParts) {
					t.Fatalf("z%d tile %d/%d: line parts differ between merged and unmerged", z, tx, ty)
				}
				if !reflect.DeepEqual(off.other, on.other) {
					t.Fatalf("z%d tile %d/%d: polygons or points changed by merging", z, tx, ty)
				}
				for layer, n := range off.lineFeats {
					if on.lineFeats[layer] > n {
						t.Errorf("z%d tile %d/%d layer %s: merging made %d features into %d", z, tx, ty, layer, n, on.lineFeats[layer])
					}
					if on.lineFeats[layer] < n {
						merged++
					}
				}
				compared++
			}
		}
	}
	t.Logf("compared %d tiles; %d layers were merged into fewer features", compared, merged)
	if merged < 20 {
		t.Fatalf("only %d layers merged anything; the test is not exercising merging", merged)
	}
}

func TestMergingMakesOneFeaturePerAttributeSet(t *testing.T) {
	src := mergeSource(22)
	idx := allIdx(src)
	z := 12
	scale := math.Ldexp(1, z)
	checked := 0
	for tx := int(0.3 * scale); tx <= int(0.3*scale)+3; tx++ {
		for ty := int(0.4 * scale); ty <= int(0.4*scale)+3; ty++ {
			on := partsOf(t, encodeWith(14, src, z, tx, ty, idx))
			sets := map[string]int{} // layer -> distinct attribute sets with lines
			for key := range on.lineParts {
				sets[strings.SplitN(key, "|", 2)[0]]++
			}
			for layer, n := range on.lineFeats {
				if n != sets[layer] {
					t.Errorf("tile %d/%d layer %s: %d line features for %d attribute sets", tx, ty, layer, n, sets[layer])
				}
				checked++
			}
		}
	}
	if checked == 0 {
		t.Fatal("no layer with lines was checked")
	}
}

func TestMergingStopsAtZoom14(t *testing.T) {
	src := randomSource(23, 700)
	idx := allIdx(src)
	z := 14
	scale := math.Ldexp(1, z)
	same := 0
	for tx := int(0.3 * scale); tx <= int(0.3*scale)+12; tx++ {
		for ty := int(0.4 * scale); ty <= int(0.4*scale)+12; ty++ {
			on, off := encodeWith(14, src, z, tx, ty, idx), encodeWith(0, src, z, tx, ty, idx)
			if !bytes.Equal(on, off) {
				t.Fatalf("tile %d/%d at zoom 14 changed when merging was switched on", tx, ty)
			}
			if on != nil {
				same++
			}
		}
	}
	if same == 0 {
		t.Fatal("no tile had content")
	}
}

// A reused encoder must give the same bytes as a fresh one: the group buffers
// are reset between tiles, and nothing may leak from one tile into the next.
func TestEncoderReuseWithMergingMatchesFresh(t *testing.T) {
	src := mergeSource(24)
	idx := allIdx(src)
	z := 12
	scale := math.Ldexp(1, z)
	shared := newEncoder()
	type tile struct{ x, y int }
	var seq []tile
	for tx := int(0.3 * scale); tx <= int(0.3*scale)+3; tx++ {
		for ty := int(0.4 * scale); ty <= int(0.4*scale)+3; ty++ {
			seq = append(seq, tile{tx, ty})
		}
	}
	// Forwards, then backwards, then the first again.
	order := append(append(append([]tile{}, seq...), reverse(seq)...), seq[0])
	for _, tl := range order {
		got := bytes.Clone(shared.encode(src, z, tl.x, tl.y, idx))
		want := bytes.Clone(newEncoder().encode(src, z, tl.x, tl.y, idx))
		if !bytes.Equal(got, want) {
			t.Fatalf("tile %d/%d from a reused encoder differs from a fresh one", tl.x, tl.y)
		}
	}
}

func reverse[T any](s []T) []T {
	out := make([]T, len(s))
	for i, v := range s {
		out[len(s)-1-i] = v
	}
	return out
}

func TestMergingShrinksTiles(t *testing.T) {
	src := mergeSource(25)
	idx := allIdx(src)
	z := 12
	scale := math.Ldexp(1, z)
	var on, off int
	for tx := int(0.3 * scale); tx <= int(0.3*scale)+5; tx++ {
		for ty := int(0.4 * scale); ty <= int(0.4*scale)+5; ty++ {
			on += len(encodeWith(14, src, z, tx, ty, idx))
			off += len(encodeWith(0, src, z, tx, ty, idx))
		}
	}
	if on >= off {
		t.Errorf("merged tiles are %d bytes, unmerged %d: merging should save the per-feature overhead", on, off)
	}
	t.Logf("raw tile bytes: %d merged, %d unmerged (%.0f%%)", on, off, 100*float64(on)/float64(off))
}
