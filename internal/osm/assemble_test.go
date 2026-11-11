package osm

import (
	"testing"

	"github.com/paulmach/orb"
)

func pts(xy ...float64) []orb.Point {
	var out []orb.Point
	for i := 0; i+1 < len(xy); i += 2 {
		out = append(out, orb.Point{xy[i], xy[i+1]})
	}
	return out
}

func TestJoinRingsFromTwoWays(t *testing.T) {
	// A square split into two ways, the second one reversed.
	a := pts(0, 0, 10, 0, 10, 10)
	b := pts(0, 0, 0, 10, 10, 10)
	rings := joinRings([][]orb.Point{a, b})
	if len(rings) != 1 {
		t.Fatalf("rings = %d, want 1", len(rings))
	}
	r := rings[0]
	if r[0] != r[len(r)-1] || len(r) < 4 {
		t.Fatalf("ring is not closed: %v", r)
	}
}

func TestOpenRingIsDropped(t *testing.T) {
	rings := joinRings([][]orb.Point{pts(0, 0, 10, 0, 10, 10)})
	if len(rings) != 0 {
		t.Fatalf("open ring kept: %v", rings)
	}
}

func TestAssembleAttachesHoleToContainingOuter(t *testing.T) {
	outer := pts(0, 0, 100, 0, 100, 100, 0, 100, 0, 0)
	hole := pts(40, 40, 60, 40, 60, 60, 40, 60, 40, 40)
	mp := assemble([][]orb.Point{outer}, [][]orb.Point{hole})
	if len(mp) != 1 {
		t.Fatalf("polygons = %d, want 1", len(mp))
	}
	if len(mp[0]) != 2 {
		t.Fatalf("rings = %d, want outer plus hole", len(mp[0]))
	}
}

func TestAssembleTwoIslands(t *testing.T) {
	a := pts(0, 0, 10, 0, 10, 10, 0, 10, 0, 0)
	b := pts(50, 50, 60, 50, 60, 60, 50, 60, 50, 50)
	mp := assemble([][]orb.Point{a, b}, nil)
	if len(mp) != 2 {
		t.Fatalf("polygons = %d, want 2", len(mp))
	}
}

func TestNodeFileFind(t *testing.T) {
	dir := t.TempDir()
	w, err := newNodeWriter(tempPath(dir, "n.bin"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for i := int64(0); i < 1000; i++ {
		id := i*i*7 + 3
		ids = append(ids, id)
		if err := w.add(id, int32(i), int32(-i)); err != nil {
			t.Fatal(err)
		}
	}
	nf, err := w.close()
	if err != nil {
		t.Fatal(err)
	}
	defer nf.close()

	for i, id := range ids {
		got, ok := nf.find(id)
		if !ok || got != i {
			t.Fatalf("find(%d) = %d, %v; want %d", id, got, ok, i)
		}
		lat, lon := nf.coordsAt(got)
		if lat != int32(i) || lon != int32(-i) {
			t.Fatalf("coords of %d = %d,%d", id, lat, lon)
		}
	}
	for _, miss := range []int64{0, 1, 4, 999999999} {
		if _, ok := nf.find(miss); ok {
			t.Fatalf("find(%d) found a node that is not there", miss)
		}
	}
}

func TestNodeWriterRejectsUnsorted(t *testing.T) {
	w, err := newNodeWriter(tempPath(t.TempDir(), "n.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.add(10, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := w.add(5, 0, 0); err == nil {
		t.Fatal("expected an error for out-of-order node IDs")
	}
}
